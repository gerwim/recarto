package graph

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLiteralEvidenceReturnsOnlyVerifiedExactLines(t *testing.T) {
	const phrase = "unexpected [cloud.1] response"
	const code = "package client\r\nfunc send() {\r\n\tpanic(\"" + phrase + "\")\r\n}\r\n"
	e, wt := indexedWorktree(t, map[string][]byte{
		"x.go": []byte(code),
		"y.go": []byte(code),
		"z.go": []byte(strings.Replace(code, "[cloud.1]", "c", 1)),
	})
	run := func(restricted []string, n int, partial bool) {
		t.Helper()
		hits, more, err := e.LiteralEvidence(t.Context(), wt, phrase, restricted)
		if err != nil || len(hits) != n || more != partial {
			t.Fatalf("scope %v: got %v, more %v, err %v", restricted, hits, more, err)
		}
		if n > 0 && (hits[0].Path != "x.go" || hits[0].Line != 3 || hits[0].Symbol != "send" ||
			hits[0].Text != "panic(\""+phrase+"\")") {
			t.Fatalf("wrong attribution %v", hits)
		}
	}
	run(nil, 2, false)
	run([]string{"x.go"}, 1, false)
	run([]string{"*.go"}, 0, false)
	run([]string{"missing.go"}, 0, false)
	writeFile(t, wt, "y.go", "// changed\n"+code)
	run(nil, 1, true)
	writeFile(t, wt, "y.go", code)
	gitInit(t, wt)
	writeFile(t, wt, ".gitignore", "y.go\n")
	run(nil, 1, true)
	gitRun(t, wt, "add", "-f", "y.go")
	run(nil, 2, false)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if hits, _, err := e.LiteralEvidence(ctx, wt, phrase, nil); !errors.Is(err, context.Canceled) || len(hits) > 0 {
		t.Errorf("cancelled scan: %v, %v", hits, err)
	}
}

func TestLiteralEvidenceRefusesSensitiveLongAndRedirectedLines(t *testing.T) {
	const phrase = "please check access"
	e, wt := indexedWorktree(t, map[string][]byte{
		"auth.go": []byte("package client\n// " + phrase + " ghp_" + strings.Repeat("a", 36) + "\n" +
			"// " + phrase + strings.Repeat("x", maxLineLen) + "\n"),
		"link.go": []byte("// " + phrase + "\n"),
	})
	if err := os.Rename(filepath.Join(wt, "link.go"), filepath.Join(wt, "other.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("other.go", filepath.Join(wt, "link.go")); err != nil {
		t.Skip(err)
	}
	hits, more, err := e.LiteralEvidence(t.Context(), wt, phrase, nil)
	if err != nil || !more || len(hits) != 0 {
		t.Fatalf("unsafe results: %v, more %v, err %v", hits, more, err)
	}
}

func TestLiteralEvidenceBoundsCoverage(t *testing.T) {
	const phrase = "several possible matches"
	const line = "// " + phrase + "\n"
	files := make(map[string][]byte)
	for i := 0; i <= maxLiteralFiles; i++ {
		files[fmt.Sprintf("file%d.go", i)] = []byte(line)
	}
	files["many.go"] = []byte(strings.Repeat(line, maxLiteralLines+1))
	e, wt := indexedWorktree(t, files)
	for _, tc := range []struct {
		paths   []string
		want    int
		partial bool
	}{
		{nil, 0, true},
		{[]string{"many.go"}, maxLiteralLines, true},
		{[]string{"file0.go"}, 1, false},
	} {
		hits, more, err := e.LiteralEvidence(t.Context(), wt, phrase, tc.paths)
		if err != nil || len(hits) != tc.want || more != tc.partial {
			t.Fatalf("scope %v: %v, more %v, err %v", tc.paths, hits, more, err)
		}
	}
}
