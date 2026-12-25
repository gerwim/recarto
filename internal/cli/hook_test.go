package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
)

func TestHookSessionStartDispatch(t *testing.T) {
	a := newTestApp(t, "main")
	var out bytes.Buffer
	in := strings.NewReader(`{"session_id":"s1","source":"startup"}`)
	if err := Hook(context.Background(), a, in, &out, []string{"session-start"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "additionalContext") {
		t.Errorf("hook session-start produced no context:\n%s", out.String())
	}
}

func TestHookTaskOnlyWithFullServer(t *testing.T) {
	a := newTestApp(t, "main") // already has a full server
	release, err := app.MarkTaskServing(a.Git.RepoID)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	for _, single := range []bool{false, true, false} {
		args := []string{"stop", "--agent", "claude"}
		if single {
			args = append(args, "--task-only")
		}
		var out bytes.Buffer
		in := strings.NewReader(`{"session_id":"hook-client"}`)
		if err := Hook(t.Context(), a, in, &out, args); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.String(), "record_memory") == single {
			t.Errorf("%v gave the wrong tool reminder: %s", args, &out)
		}
	}
}

func TestHookUnknownEventErrors(t *testing.T) {
	a := newTestApp(t, "main")
	err := Hook(context.Background(), a, strings.NewReader("{}"), &bytes.Buffer{}, []string{"bogus"})
	if err == nil {
		t.Error("expected error for unknown hook event")
	}
}

func TestHookRequiresEvent(t *testing.T) {
	a := newTestApp(t, "main")
	if err := Hook(context.Background(), a, strings.NewReader("{}"), &bytes.Buffer{}, nil); err == nil {
		t.Error("expected error when no event is given")
	}
}

func TestHookAgentSelectsCopilotPayload(t *testing.T) {
	a := newTestApp(t, "main")
	// Copilot camelCase payload: a bad (claude) parse would not stamp the session.
	in := strings.NewReader(`{"sessionId":"cop-1","source":"new"}`)
	var out bytes.Buffer
	if err := Hook(context.Background(), a, in, &out, []string{"session-start", "--agent", "copilot"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "additionalContext") {
		t.Errorf("copilot session-start should emit additionalContext:\n%s", out.String())
	}
	var agent string
	if err := a.Store.DB.QueryRowContext(context.Background(),
		`SELECT agent FROM sessions WHERE id='cop-1'`).Scan(&agent); err != nil {
		t.Fatalf("copilot session row not created (payload not parsed as camelCase): %v", err)
	}
	if agent != "copilot" {
		t.Errorf("sessions.agent = %q, want copilot", agent)
	}
}

func TestHookUnknownAgentErrors(t *testing.T) {
	a := newTestApp(t, "main")
	err := Hook(context.Background(), a, strings.NewReader("{}"), &bytes.Buffer{}, []string{"session-start", "--agent", "vim"})
	if err == nil {
		t.Error("expected error for unknown agent")
	}
}

// panicReader panics on the first read — standing in for any bug inside a hook.
type panicReader struct{}

func (panicReader) Read([]byte) (int, error) { panic("boom") }

// TestRunHookFailsOpen: with no store able to open, every hook kind of every
// host writes nothing to stdout (exit 0 is Run returning nil), and a panic
// inside a hook is swallowed the same way.
func TestRunHookFailsOpen(t *testing.T) {
	t.Chdir(t.TempDir())
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECARTO_CACHE_DIR", blocker) // a file: no store can be created under it
	for _, k := range []string{"RECARTO_WORKSPACE", "RECARTO_REPOS", "RECARTO_SYNC_URL", "RECARTO_SYNC_KEY"} {
		t.Setenv(k, "")
	}
	// The user's config could switch these hooks off before they open.
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	file, _ := json.Marshal(filepath.Join(cwd, "a.go")) // inside the served (non-git) cwd
	payloads := map[string]string{
		"claude":   `{"session_id":"s","tool_input":{"file_path":` + string(file) + `,"pattern":"Foo","command":"rg Foo"}}`,
		"copilot":  `{"sessionId":"s","toolArgs":{"path":` + string(file) + `,"pattern":"Foo"}}`,
		"opencode": `{"session_id":"s","file_path":` + string(file) + `,"pattern":"Foo","command":"rg Foo"}`,
	}
	for agent, payload := range payloads {
		for _, event := range []string{"session-start", "post-read", "post-edit", "augment", "stop", "shell"} {
			in := payload
			if agent == "copilot" && event == "shell" {
				in = `{"sessionId":"s","toolName":"bash","toolArgs":{"command":"rg Foo"}}`
			}
			var out bytes.Buffer
			runHook(context.Background(), strings.NewReader(in), &out, []string{event, "--agent", agent})
			if out.Len() != 0 {
				t.Errorf("%s %s with no store: wrote %q, want nothing", agent, event, out.String())
			}
		}
	}
	var out bytes.Buffer
	runHook(context.Background(), panicReader{}, &out, []string{"post-read"})
	if out.Len() != 0 {
		t.Errorf("panicking hook wrote %q", out.String())
	}

	// agy fails open across all 6 hook events with either empty stdout or {}.
	agyPayloads := map[string]string{
		"session-start":  `{"conversationId":"s","cwd":` + string(file) + `}`,
		"post-read":      `{"conversationId":"s","cwd":` + string(file) + `,"stepIdx":1,"toolCall":{"name":"read_file","args":{"Path":` + string(file) + `}}}`,
		"post-edit":      `{"conversationId":"s","cwd":` + string(file) + `,"stepIdx":2,"toolCall":{"name":"edit_file","args":{"Path":` + string(file) + `}}}`,
		"shell":          `{"conversationId":"s","cwd":` + string(file) + `,"stepIdx":3,"toolCall":{"name":"run_command","args":{"CommandLine":"rg Foo"}}}`,
		"pre-invocation": `{"conversationId":"s","cwd":` + string(file) + `}`,
		"stop":           `{"conversationId":"s","cwd":` + string(file) + `}`,
	}
	for event, p := range agyPayloads {
		var agyOut bytes.Buffer
		runHook(context.Background(), strings.NewReader(p), &agyOut, []string{event, "--agent", "agy"})
		got := strings.TrimSpace(agyOut.String())
		if got != "" && got != "{}" {
			t.Errorf("agy %s with no store: wrote %q, want empty or {}", event, agyOut.String())
		}
	}
	var agyPanic bytes.Buffer
	runHook(context.Background(), panicReader{}, &agyPanic, []string{"pre-invocation", "--agent", "agy"})
	if got := strings.TrimSpace(agyPanic.String()); got != "" && got != "{}" {
		t.Errorf("panicking agy hook wrote %q", agyPanic.String())
	}
}

// An event whose files and search paths all lie outside every served repo
// opens no store; one that reaches the served repo does.
func TestRunHookOutsideServedReposOpensNoStore(t *testing.T) {
	t.Chdir(t.TempDir()) // a non-git cwd serves only itself
	cwd, _ := os.Getwd()
	for _, k := range []string{"RECARTO_WORKSPACE", "RECARTO_REPOS", "RECARTO_SYNC_URL", "RECARTO_SYNC_KEY"} {
		t.Setenv(k, "")
	}
	outside := t.TempDir()
	payload := func(input map[string]string) string {
		b, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": cwd, "tool_input": input})
		return string(b)
	}
	for _, tc := range []struct {
		name, event, payload string
		opens                bool
	}{
		{"post-edit outside", "post-edit", payload(map[string]string{"file_path": filepath.Join(outside, "x.go")}), false},
		{"grep outside", "augment", payload(map[string]string{"pattern": "Foo", "path": outside}), false},
		{"shell search outside", "shell", payload(map[string]string{"command": "rg Foo " + filepath.ToSlash(outside)}), false},
		{"grep inside", "augment", payload(map[string]string{"pattern": "Foo", "path": cwd}), true},
		{"shell search inside", "shell", payload(map[string]string{"command": "rg Foo ."}), true},
	} {
		cache := t.TempDir()
		t.Setenv("RECARTO_CACHE_DIR", cache)
		t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
		var out bytes.Buffer
		runHook(context.Background(), strings.NewReader(tc.payload), &out, []string{tc.event})
		if !tc.opens && out.Len() != 0 {
			t.Errorf("%s: output %q", tc.name, out.String())
		}
		entries, _ := os.ReadDir(cache)
		opened := slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() != "gitctx" })
		if opened != tc.opens {
			t.Errorf("%s: opened a store = %v, want %v", tc.name, opened, tc.opens)
		}
	}
}

// A search counts where its path leads, and the worktree where it leads: a
// non-git cwd entered through a link is served under the link's name.
func TestRunHookSearchThroughSymlink(t *testing.T) {
	repo, outside, links := t.TempDir(), t.TempDir(), t.TempDir()
	cwd, out := filepath.Join(links, "cwd"), filepath.Join(links, "out")
	if err := os.Symlink(repo, cwd); err != nil {
		t.Skipf("no symlinks here: %v", err)
	}
	if err := os.Symlink(outside, out); err != nil {
		t.Fatal(err)
	}
	t.Chdir(cwd)
	for _, k := range []string{"RECARTO_WORKSPACE", "RECARTO_REPOS", "RECARTO_SYNC_URL", "RECARTO_SYNC_KEY"} {
		t.Setenv(k, "")
	}
	payload := func(input map[string]string) string {
		b, err := json.Marshal(map[string]any{"session_id": "s", "cwd": cwd, "tool_input": input})
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	for _, tc := range []struct {
		name, event, payload string
		opens                bool
	}{
		{"grep at the real path", "augment", payload(map[string]string{"pattern": "Foo", "path": repo}), true},
		{"shell search through the cwd link", "shell", payload(map[string]string{"command": "rg Foo " + filepath.ToSlash(cwd)}), true},
		{"shell search through a link outside", "shell", payload(map[string]string{"command": "rg Foo " + filepath.ToSlash(out)}), false},
	} {
		cache := t.TempDir()
		t.Setenv("RECARTO_CACHE_DIR", cache)
		t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
		var buf bytes.Buffer
		runHook(context.Background(), strings.NewReader(tc.payload), &buf, []string{tc.event})
		if !tc.opens && buf.Len() != 0 {
			t.Errorf("%s: output %q", tc.name, buf.String())
		}
		entries, err := os.ReadDir(cache)
		if err != nil {
			t.Fatal(err)
		}
		opened := slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() != "gitctx" })
		if opened != tc.opens {
			t.Errorf("%s: opened a store = %v, want %v", tc.name, opened, tc.opens)
		}
	}
}

// A shell call that neither searches nor prints a served repo's file — or
// whose search another per-command hook answers — opens no store.
func TestRunHookShellWithNothingToDoOpensNoStore(t *testing.T) {
	t.Chdir(t.TempDir()) // a non-git cwd serves only itself
	cwd, _ := os.Getwd()
	cache := t.TempDir()
	t.Setenv("RECARTO_CACHE_DIR", cache)
	for _, k := range []string{"RECARTO_WORKSPACE", "RECARTO_REPOS", "RECARTO_SYNC_URL", "RECARTO_SYNC_KEY"} {
		t.Setenv(k, "")
	}
	outside := filepath.Join(t.TempDir(), "x.go")
	if err := os.WriteFile(outside, []byte("package x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ command, cmd string }{
		{"go build ./... && git status", ""},
		{"go test ./... | grep FAIL", "grep"},
		{"cat " + filepath.ToSlash(outside), "cat"},
		{"rg Foo | head", "head"}, // the rg hook answers it
		{"rg Foo | head", "grep"}, // a hook Claude Code would not even start
	} {
		payload, _ := json.Marshal(map[string]any{"session_id": "s", "cwd": cwd, "tool_name": "Bash", "tool_input": map[string]string{"command": tc.command}})
		args := []string{"shell"}
		if tc.cmd != "" {
			args = append(args, "--cmd", tc.cmd)
		}
		var out bytes.Buffer
		runHook(context.Background(), bytes.NewReader(payload), &out, args)
		if out.Len() != 0 {
			t.Errorf("%s --cmd %s: output %q", tc.command, tc.cmd, out.String())
		}
	}
	entries, _ := os.ReadDir(cache)
	for _, e := range entries {
		if e.Name() != "gitctx" {
			t.Errorf("a shell call with nothing to do opened a store: %s", e.Name())
		}
	}
}

// The hook whose --cmd owns the line answers it.
func TestHookShellOwnerAnswers(t *testing.T) {
	a := newTestApp(t, "main")
	in := `{"session_id":"s","cwd":"/repo","tool_input":{"command":"rg Foo | head"}}`
	for cmd, want := range map[string]bool{"rg": true, "head": false} {
		var out bytes.Buffer
		if err := Hook(context.Background(), a, strings.NewReader(in), &out, []string{"shell", "--cmd", cmd}); err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(out.String(), "search_content"); got != want {
			t.Errorf("--cmd %s answered = %v, want %v: %q", cmd, got, want, out.String())
		}
	}
}

// A session start makes one index attempt per worktree: the background warm
// leaves out the worktree whose first index the hook started.
func TestRunHookSessionStartAttemptsOnce(t *testing.T) {
	repo := t.TempDir()
	initGitRepo(t, repo, map[string]string{"a.go": "package p\n\nfunc A() {}\n"})
	t.Chdir(repo)
	for _, k := range []string{"RECARTO_WORKSPACE", "RECARTO_REPOS", "RECARTO_SYNC_URL", "RECARTO_SYNC_KEY"} {
		t.Setenv(k, "")
	}
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	var started, skipped []string
	prevIndex, prevWarm := startIndex, startWarm
	t.Cleanup(func() { startIndex, startWarm = prevIndex, prevWarm })
	startIndex = func(_, wt string) (<-chan error, error) {
		started = append(started, wt)
		done := make(chan error, 1)
		done <- errors.New("git ls-files: exit status 1")
		return done, nil
	}
	startWarm = func(w warmRun) error {
		skipped = w.skip
		return nil
	}
	sessionStart := func(id string) string {
		t.Helper()
		var out bytes.Buffer
		runHook(context.Background(), strings.NewReader(`{"session_id":"`+id+`","source":"startup"}`), &out, []string{"session-start"})
		return out.String()
	}

	got := sessionStart("s1")
	wt := realDir(t, repo)
	if !slices.Equal(started, []string{wt}) || !slices.Equal(skipped, []string{wt}) {
		t.Fatalf("started %v, warm skipped %v; want one start of %s, left out of warm", started, skipped, wt)
	}
	if !strings.Contains(got, "not built yet") {
		t.Errorf("failed first index: want the not-built line:\n%s", got)
	}

	a, err := app.Open(app.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := Warm(context.Background(), a, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	started, skipped = nil, []string{"unset"}
	sessionStart("s2")
	if len(started) != 0 || skipped != nil {
		t.Errorf("indexed worktree: started %v, warm skipped %v; want neither", started, skipped)
	}
}

// realDir is dir with its symlinks resolved, as git names a worktree.
func realDir(t *testing.T, dir string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// From a folder without code serving a repo, session start hands the folder to
// the background warm to check for code, with the conversation's id.
func TestRunHookSessionStartFromAFolderWithoutCode(t *testing.T) {
	a, folder, repo := scratchServing(t)
	if err := Warm(context.Background(), a, nil); err != nil {
		t.Fatal(err)
	}
	t.Chdir(folder)
	prev := startWarm
	t.Cleanup(func() { startWarm = prev })
	var got warmRun
	startWarm = func(w warmRun) error {
		got = w
		return nil
	}
	var out bytes.Buffer
	runHook(context.Background(), strings.NewReader(`{"session_id":"s1","source":"startup"}`), &out, []string{"session-start"})
	if !slices.Equal(got.ifCode, []string{folder}) || got.session != "s1" || slices.Contains(got.skip, repo) {
		t.Fatalf("warm run %+v", got)
	}
	if !strings.Contains(out.String(), "lib") {
		t.Errorf("block lacks the repo: %s", out.String())
	}
}

func TestRunHookAgyWorkDirAndFastPaths(t *testing.T) {
	for _, k := range []string{"RECARTO_WORKSPACE", "RECARTO_REPOS", "RECARTO_SYNC_URL", "RECARTO_SYNC_KEY"} {
		t.Setenv(k, "")
	}
	cacheDir := t.TempDir()
	t.Setenv("RECARTO_CACHE_DIR", cacheDir)
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))

	repo := t.TempDir()
	initGitRepo(t, repo, map[string]string{"a.go": "package p\n\nfunc A() {}\n"})
	configDir := t.TempDir() // simulates ~/.gemini/config outside the repo
	t.Chdir(configDir)

	var indexDir, warmDir string
	prevIndex, prevWarm := startIndex, startWarm
	t.Cleanup(func() { startIndex, startWarm = prevIndex, prevWarm })
	startIndex = func(dir, wt string) (<-chan error, error) {
		indexDir = dir
		done := make(chan error, 1)
		done <- nil
		return done, nil
	}
	startWarm = func(w warmRun) error {
		warmDir = w.dir
		return nil
	}

	// SessionStart from configDir resolves repo from payload cwd and propagates it to startIndex/startWarm.
	var ssOut bytes.Buffer
	runHook(context.Background(), strings.NewReader(`{"conversationId":"agy-wd","cwd":"`+repo+`"}`), &ssOut, []string{"session-start", "--agent", "antigravity"})
	if indexDir != repo || warmDir != repo {
		t.Fatalf("resolved dirs: startIndex=%q startWarm=%q, want %q", indexDir, warmDir, repo)
	}

	// Fast paths: idle pre-invocation and non-search run_command open no store when cache dir is a file.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECARTO_CACHE_DIR", blocker)
	var preOut, shellOut bytes.Buffer
	runHook(context.Background(), strings.NewReader(`{"conversationId":"agy-idle","cwd":"`+repo+`"}`), &preOut, []string{"pre-invocation", "--agent", "agy"})
	if strings.TrimSpace(preOut.String()) != "{}" {
		t.Errorf("idle pre-invocation = %q, want {}", preOut.String())
	}
	runHook(context.Background(), strings.NewReader(`{"conversationId":"agy-idle","cwd":"`+repo+`","toolCall":{"name":"run_command","args":{"CommandLine":"echo hello"}}}`), &shellOut, []string{"shell", "--agent", "agy"})
	if strings.TrimSpace(shellOut.String()) != "{}" {
		t.Errorf("non-search run_command = %q, want {}", shellOut.String())
	}

	// Stop from configDir using workspacePaths[0] fallback closes the session in repo's store.
	t.Setenv("RECARTO_CACHE_DIR", cacheDir)
	var stopOut bytes.Buffer
	runHook(context.Background(), strings.NewReader(`{"conversationId":"agy-wd","workspacePaths":["`+repo+`"]}`), &stopOut, []string{"stop", "--agent", "agy"})
	if strings.TrimSpace(stopOut.String()) != "{}" {
		t.Errorf("stop = %q, want {}", stopOut.String())
	}
	a, err := app.Open(app.Config{CWD: repo})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()
	var agentName string
	var endedAt int64
	if err := a.Store.DB.QueryRowContext(context.Background(), `SELECT agent, ended_at FROM sessions WHERE id='agy-wd'`).Scan(&agentName, &endedAt); err != nil {
		t.Fatal(err)
	}
	if agentName != "agy" || endedAt == 0 {
		t.Fatalf("session agy-wd: agent=%q ended_at=%d, want agy and non-zero", agentName, endedAt)
	}
}
