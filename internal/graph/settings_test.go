package graph

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/configsearch"
)

func TestSettingsRespectReadBoundaries(t *testing.T) {
	e, wt := indexedWorktree(t, nil)
	gitInit(t, wt)
	other := t.TempDir()
	writeFile(t, other, "Dockerfile", "ARG CLOUD_VERSION=5\n")
	writeFile(t, wt, "Dockerfile", "ARG CLOUD_VERSION=1\n")
	writeFile(t, wt, ".gitignore", "Dockerfile.ignored\n")
	writeFile(t, wt, "Dockerfile.ignored", "ARG CLOUD_VERSION=2\n")
	writeFile(t, wt, "Dockerfile.big", "ARG CLOUD_VERSION=3\n"+strings.Repeat("#", maxSettingFile))
	writeFile(t, wt, "Dockerfile.bin", "ARG CLOUD_VERSION=4\n\x00")
	if err := os.Symlink(filepath.Join(other, "Dockerfile"), filepath.Join(wt, "Dockerfile.link")); err != nil {
		t.Skipf("symlink not available: %v", err)
	}
	query, ok := configsearch.Plan("Where is CLOUD_VERSION pinned?")
	if !ok {
		t.Fatal("no plan")
	}
	hits, partial, err := e.Settings(t.Context(), wt, query, false)
	if err != nil || !partial || len(hits) != 1 || hits[0].Path != "Dockerfile" {
		t.Fatalf("read a redirected, oversize, binary or ignored file: %+v %v %v", hits, partial, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if hits, _, err = e.Settings(ctx, wt, query, false); !errors.Is(err, context.Canceled) || len(hits) != 0 {
		t.Errorf("cancelled scan: %+v, %v", hits, err)
	}
}

func TestSettingsPrioritizePathsBeforeFileLimit(t *testing.T) {
	e, wt := indexedWorktree(t, nil)
	for i := range maxSettingFiles + 1 {
		writeFile(t, wt, fmt.Sprintf("Dockerfile.env%d", i), "ARG CLOUD_VERSION=2\n")
	}
	writeFile(t, wt, "Dockerfile.west", "ARG CLOUD_VERSION=3\n")
	q, _ := configsearch.Plan("What Cloud version ships in the west image?")
	got, partial, err := e.Settings(t.Context(), wt, q, false)
	if err != nil || !partial || len(got) != 1 || got[0].Path != "Dockerfile.west" {
		t.Fatalf("priority lost: %+v partial=%v err=%v", got, partial, err)
	}
	q, _ = configsearch.Plan("Which version of Cloud is pinned in Dockerfile.west?")
	got, partial, err = e.Settings(t.Context(), wt, q, false)
	if err != nil || partial || len(got) != 1 || got[0].Path != "Dockerfile.west" {
		t.Fatalf("explicit path missed: %+v partial=%v err=%v", got, partial, err)
	}
	q, _ = configsearch.Plan("Which version of Cloud is pinned?")
	got, partial, err = e.Settings(t.Context(), wt, q, false)
	if err != nil || !partial || len(got) != maxSettings {
		t.Fatalf("uncapped: %+v partial=%v err=%v", got, partial, err)
	}
}

func TestSettingReferencesRequireLiveGitMembership(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"retry.go": []byte("package job\nfunc RetryLimit() string { return get(\"RETRY_LIMIT\") }\n"),
	})
	gitInit(t, wt)
	settings := []configsearch.Match{{Path: "Dockerfile", Key: "RETRY_LIMIT", Text: "ENV RETRY_LIMIT=5", Line: 1}}
	check := func(want int) {
		t.Helper()
		hits, err := e.SettingReferences(t.Context(), wt, settings, false, true)
		if err != nil || len(hits) != want {
			t.Fatalf("want %d references, got %+v, %v", want, hits, err)
		}
	}
	check(1)
	writeFile(t, wt, ".gitignore", "retry.go\n")
	check(0)
}

func TestSettingReferencesRequireTheExactKeyAndFile(t *testing.T) {
	row := configsearch.Match{Path: "prod/Dockerfile", Key: "SHORE_VERSION"}
	for _, test := range []struct {
		file, key string
		want      int
	}{
		{"prod/Dockerfile", "SHORE_VERSION", 48},
		{"demo/Dockerfile", "SHORE_VERSION", 0},
		{"not-prod/Dockerfile", "SHORE_VERSION", 0},
		{"prod/Dockerfile", "OLD_SHORE_VERSION", 0},
		{"prod/Dockerfile", "SHORE_VERSION_DEV", 0},
	} {
		def := SourceDefinition{StartLine: 46, Text: fmt.Sprintf("read(%q)\n// assert \"SHORE_VERSION=2\"\nverify(\"ARG %s=1\")", test.file, test.key)}
		if line, _ := settingMention(row, def, true); line != test.want {
			t.Errorf("wrong match at %d: %+v", line, test)
		}
	}
}

func TestSettingsScopedPathsKeepLiveMembership(t *testing.T) {
	e, wt := indexedWorktree(t, nil)
	gitInit(t, wt)
	writeFile(t, wt, ".gitignore", "hidden/app.json\n")
	for _, name := range []string{"app.json", "module/app.json", "hidden/app.json"} {
		writeFile(t, wt, name, `{"port": 3001}`)
	}
	q, _ := configsearch.Plan("Which port is set in module/app.json and hidden/app.json?")
	matches, partial, err := e.Settings(t.Context(), wt, q, false)
	if err != nil || partial || len(matches) != 1 || matches[0].Path != "module/app.json" {
		t.Fatalf("expected just the visible path, got %v partial=%v err=%v", matches, partial, err)
	}
	writeFile(t, wt, ".gitignore", "module/app.json\n")
	matches, partial, err = e.Settings(t.Context(), wt, q, false)
	if err != nil || partial || len(matches) != 1 || matches[0].Path != "hidden/app.json" {
		t.Fatalf("expected to see changed ignore rules, got %v partial=%v err=%v", matches, partial, err)
	}
}

func TestQuestionVerifiesWeakKeyReferences(t *testing.T) {
	const code = `package frames
func FrameSize() int {
    n, err := strconv.Atoi(os.Getenv("FRAME_SIZE"))
    if err != nil { return 64 }
    return n
}`
	const question = "The renderer gets a frame size of 64 for a nonnumeric FRAME_SIZE. Which conversion fails?"
	for _, tc := range []struct {
		name, file, body string
		want             int
	}{
		{"reader", "frame.go", code, 1},
		{"prefix", "frame.go", strings.Replace(code, "FRAME_SIZE", "FRAME_SIZE_MAX", 1), 0},
		{"constant", "frame.go", strings.Replace(code, `"FRAME_SIZE"`, "FRAME_SIZE", 1), 0},
		{"comment", "frame.go", "package frames\nfunc FrameSize() int {\n // read \"FRAME_SIZE\"\n return 64\n}", 0},
		{"test", "frame_test.go", code, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e, wt := indexedWorktree(t, map[string][]byte{tc.file: []byte(tc.body)})
			gitInit(t, wt)
			check := func(task string, want int) {
				t.Helper()
				hits, err := e.Search(t.Context(), wt, task, "", "", 5)
				if err != nil || len(hits) != want || (want == 1 && (hits[0].Name != "FrameSize" || hits[0].DirectMatch())) {
					t.Fatalf("%q: got %+v, %v", task, hits, err)
				}
			}
			check(question, tc.want)
			if tc.want == 1 {
				writeFile(t, wt, ".gitignore", tc.file+"\n")
				check(question, 0)
				writeFile(t, wt, ".gitignore", "")
				writeFile(t, wt, tc.file, strings.Replace(code, "FRAME_SIZE", "PREVIEW_SIZE", 1))
				check(question, 0)
			}
		})
	}
}
