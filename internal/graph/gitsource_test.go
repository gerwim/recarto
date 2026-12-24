package graph

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func gitInit(t *testing.T, dir string) {
	t.Helper()
	for _, args := range [][]string{
		{"init"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
}

func TestGitSourceHonorsGitignore(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir)
	writeFile(t, dir, ".gitignore", "ignored.go\n")
	writeFile(t, dir, "tracked.go", "package p\nfunc A(){}")
	writeFile(t, dir, "ignored.go", "package p\nfunc Ignored(){}")
	writeFile(t, dir, "untracked.go", "package p\nfunc U(){}")
	// stage tracked.go so it is --cached
	if out, err := exec.Command("git", "-C", dir, "add", "tracked.go").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}

	entries, err := NewSource(dir).List()
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	if !slices.Contains(paths, "tracked.go") || !slices.Contains(paths, "untracked.go") {
		t.Errorf("paths = %v, want tracked.go + untracked.go", paths)
	}
	if slices.Contains(paths, "ignored.go") {
		t.Errorf("paths = %v, must NOT include the gitignored file", paths)
	}
}

func TestWorktreeTokenEmptyForNonGit(t *testing.T) {
	if WorktreeToken(t.Context(), t.TempDir(), "") != "" {
		t.Error("non-git worktree should yield an empty token")
	}
}

func TestWorktreeTokenChangesWithCommit(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir)
	writeFile(t, dir, "a.go", "package p\nfunc A(){}")
	if out, err := exec.Command("git", "-C", dir, "add", "a.go").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v\n%s", err, out)
	}
	if out, err := exec.Command("git", "-C", dir, "commit", "-m", "init").CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}
	tok1 := WorktreeToken(t.Context(), dir, "")
	if tok1 == "" {
		t.Fatal("token must not be empty for a git repo")
	}

	// Dirty the worktree.
	writeFile(t, dir, "b.go", "package p\nfunc B(){}")
	tok2 := WorktreeToken(t.Context(), dir, "")
	if tok1 == tok2 {
		t.Error("token must change when working tree is dirtied")
	}
}

func TestWorktreeTokenChangesOnReeditOfAlreadyDirtyFile(t *testing.T) {
	dir := t.TempDir()
	gitInit(t, dir)
	writeFile(t, dir, "a.go", "package p\nfunc A(){}")
	for _, args := range [][]string{{"add", "a.go"}, {"commit", "-m", "init"}} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	// Dirty a.go: `git status --porcelain` now reports "M a.go".
	writeFile(t, dir, "a.go", "package p\nfunc A(){ B() }")
	p := filepath.Join(dir, "a.go")
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	tok1 := WorktreeToken(t.Context(), dir, "")

	// Re-edit the ALREADY-dirty file with same-length content (B -> C) but a later
	// mtime, exactly as a real second edit would. The porcelain line stays
	// "M a.go" and the size is unchanged, so only the dirty file's mtime
	// distinguishes the two states — the token must still change.
	writeFile(t, dir, "a.go", "package p\nfunc A(){ C() }")
	newer := time.Now()
	if err := os.Chtimes(p, newer, newer); err != nil {
		t.Fatal(err)
	}
	tok2 := WorktreeToken(t.Context(), dir, "")

	if tok1 == tok2 {
		t.Error("token must change when an already-dirty file is re-edited (mtime moved)")
	}
}

func TestNewSourceFallsBackToFSSourceForNonGit(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.go", "package p\nfunc A(){}")
	writeFile(t, dir, filepath.Join("sub", "b.go"), "package p\nfunc B(){}")

	entries, err := NewSource(dir).List()
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, e := range entries {
		paths = append(paths, e.Path)
	}
	if !slices.Contains(paths, "a.go") {
		t.Errorf("paths = %v, want a.go in fallback", paths)
	}
}

// Re-editing an untracked file does not change its containing directory's
// timestamp. Git's path quoting and collapsing must never hide that edit.
func TestWorktreeTokenOrdinaryAndUntrackedPaths(t *testing.T) {
	for _, path := range []string{"new/pkg/code.go", "source file.go", "café.go", "name -> suffix.go", " leading.go", "line\nbreak.go"} {
		t.Run(path, func(t *testing.T) {
			if runtime.GOOS == "windows" && strings.ContainsAny(path, "\n>") {
				t.Skip("invalid Windows filename")
			}
			root := t.TempDir()
			gitInit(t, root)
			// A user may suppress untracked files in their interactive status.
			if path == " leading.go" {
				if out, err := exec.Command("git", "-C", root, "config", "status.showUntrackedFiles", "no").CombinedOutput(); err != nil {
					t.Fatalf("git config: %v: %s", err, out)
				}
			}
			file := filepath.Join(root, path)
			stamp := time.Unix(1_700_000_000, 0)
			writeFile(t, root, path, "package p\nfunc Before(){}")
			if err := os.Chtimes(file, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			first := WorktreeToken(t.Context(), root, "")
			if first == "" || WorktreeToken(t.Context(), root, "") != first {
				t.Fatal("expected a stable token even before the first commit")
			}
			writeFile(t, root, path, "package p\nfunc AfterX(){}")
			stamp = stamp.Add(2 * time.Second)
			if err := os.Chtimes(file, stamp, stamp); err != nil {
				t.Fatal(err)
			}
			if second := WorktreeToken(t.Context(), root, ""); second == "" || first == second {
				t.Fatalf("second edit to %q did not change the token", path)
			}
		})
	}
}

func TestReconcileSameMillisecondChange(t *testing.T) {
	e, root := newTestEngine(t), t.TempDir()
	gitInit(t, root)
	path := filepath.Join(root, "a.go")
	stamp := time.Unix(1_700_000_000, 0)
	refresh := func(name string, when time.Time) time.Time {
		t.Helper()
		writeFile(t, root, "a.go", "package p\nfunc "+name+"(){}")
		if err := os.Chtimes(path, when, when); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := e.ReconcileIfStale(t.Context(), root, NewSource(root), WorktreeToken(t.Context(), root, "")); err != nil {
			t.Fatal(err)
		}
		return info.ModTime()
	}
	first := refresh("VersionA", stamp)
	second := refresh("VersionB", stamp.Add(500*time.Microsecond))
	if first.Equal(second) || first.UnixMilli() != second.UnixMilli() {
		t.Skip("filesystem does not retain sub-millisecond timestamps")
	}
	if ok, err := e.HasSymbol(t.Context(), root, "a.go", "VersionB"); err != nil || !ok {
		t.Fatalf("second edit not indexed: %v, %v", ok, err)
	}
}

func TestWorktreeTokenInSubdirectoryFollowsTrackedEdits(t *testing.T) {
	root := t.TempDir()
	gitInit(t, root)
	for _, path := range []string{"sub/hello world.go", "other/b.go"} {
		writeFile(t, root, path, "package p\nfunc A(){}")
	}
	for _, args := range [][]string{{"add", "."}, {"commit", "-m", "initial"}} {
		if out, err := exec.Command("git", append([]string{"-C", root}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	sub := filepath.Join(root, "sub")
	read := func() string {
		t.Helper()
		value := WorktreeToken(t.Context(), sub, "")
		if value == "" {
			t.Fatal("git should report a token for the subdirectory")
		}
		return value
	}
	initial := read()
	writeFile(t, root, "other/b.go", "package p\nfunc Elsewhere(){}")
	if read() != initial {
		t.Fatal("edit outside scope changed the token")
	}
	writeFile(t, sub, "hello world.go", "package p\nfunc B(){}")
	first := read()
	writeFile(t, sub, "hello world.go", "package p\nfunc Longer(){}")
	if first == initial || first == read() {
		t.Fatal("a tracked edit to a file with spaces was missed")
	}
}

func TestStatusPath(t *testing.T) {
	for record, want := range map[string]string{
		"1 .M N... 100644 100644 100644 hash hash  a b.go":                     " a b.go",
		"u UU N... 100644 100644 100644 100644 hash hash hash conflict/sub.go": "conflict/sub.go",
		"?  path\nwith spaces.go":                                              " path\nwith spaces.go",
		"x unexpected record":                                                  "",
		"1 truncated":                                                          "",
	} {
		if got := statusPath(record); got != want {
			t.Errorf("statusPath(%q) = %q, want %q", record, got, want)
		}
	}
}

func TestEditedFileRespectsListingRules(t *testing.T) {
	e := newTestEngine(t)
	wt := t.TempDir()
	writeFile(t, wt, "vendor/ignored.go", "package p\nfunc Unlisted() {}\n")
	check := func(path string, indexed bool) {
		t.Helper()
		if err := e.ReindexEditedFile(t.Context(), wt, path); err != nil {
			t.Fatal(err)
		}
		got, err := e.FileSymbolNames(t.Context(), wt, path)
		if err != nil || (len(got) > 0) != indexed {
			t.Fatalf("edited %q: symbols %v, %v, want indexed=%v", path, got, err, indexed)
		}
	}
	check("vendor/ignored.go", false)
	gitInit(t, wt)
	writeFile(t, wt, ".gitignore", "/local.go\n")
	writeFile(t, wt, "local.go", "package p\nfunc Local() {}\n")
	writeFile(t, wt, "file name.go", "package p\nfunc Listed() {}\n")
	check("local.go", false)
	check("file name.go", true)
	// A tracked file can match an ignore rule.
	if out, err := exec.Command("git", "-C", wt, "add", "-f", "local.go").CombinedOutput(); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	check("local.go", true)
}

func TestSourcesDoNotReadThroughAnExternalLink(t *testing.T) {
	wt, outside := t.TempDir(), t.TempDir()
	writeFile(t, outside, "private.go", "package outside\nfunc External() {}\n")
	for name, target := range map[string]string{"dir": outside, "file.go": filepath.Join(outside, "private.go")} {
		if err := os.Symlink(target, filepath.Join(wt, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	gitInit(t, wt)
	for _, src := range []Source{NewSource(wt), FSSource{Root: wt}} {
		files, err := src.List()
		if err != nil || len(files) != 0 {
			t.Errorf("%T listed %v, %v", src, files, err)
		}
		read, done, err := openWorklistReader(src)
		if err != nil {
			t.Fatal(err)
		}
		defer done()
		for _, path := range []string{"file.go", "dir/private.go", "../private.go"} {
			if data, err := read(path); err == nil || len(data) != 0 {
				t.Errorf("%T worklist read %q from outside the worktree", src, path)
			}
			if data, err := src.Read(path); err == nil || len(data) != 0 {
				t.Errorf("%T read %q from outside the worktree", src, path)
			}
		}
	}
}

type virtualSource struct{ FSSource }

func (virtualSource) Read(path string) ([]byte, error) {
	return []byte("virtual " + path), nil
}

func TestWorklistReaderKeepsReadOverrides(t *testing.T) {
	read, done, err := openWorklistReader(virtualSource{})
	if err != nil {
		t.Fatal(err)
	}
	defer done()
	if got, err := read("a.go"); err != nil || string(got) != "virtual a.go" {
		t.Fatalf("read = %q, %v", got, err)
	}
}

func TestWorktreeTokenExpandsUntrackedDirectories(t *testing.T) {
	for _, cache := range []string{"false", "true"} {
		t.Run(cache, func(t *testing.T) {
			ctx := t.Context()
			root := t.TempDir()
			gitInit(t, root)
			t.Setenv("GIT_OPTIONAL_LOCKS", "1")
			writeFile(t, root, ".gitignore", "*.ignored\n")
			gitRun(t, root, "add", ".gitignore")
			gitRun(t, root, "config", "core.untrackedCache", cache)
			writeFile(t, root, "flat.go", "package p")
			writeFile(t, root, "other/sub/file.go", "package p")
			const path = "-x [new]/sub/added.go"
			writeFile(t, root, path, "package p")
			stamp := time.Unix(1_700_000_000, 0)
			stamped := func() {
				t.Helper()
				if err := os.Chtimes(filepath.Join(root, path), stamp, stamp); err != nil {
					t.Fatal(err)
				}
			}
			stamped()
			first := IndexToken(ctx, root)
			if first == "" || WorktreeToken(ctx, root, "") != first {
				t.Fatal("index and read-only status disagree")
			}
			writeFile(t, root, "-x [new]/extra.ignored", "ignored")
			if got := WorktreeToken(ctx, root, ""); got != first {
				t.Error("adding ignored content changed the token")
			}
			writeFile(t, root, path, "package q")
			stamp = stamp.Add(2 * time.Second)
			stamped()
			second := WorktreeToken(ctx, root, "")
			if second == "" || second == first {
				t.Fatal("same-size edit in an untracked subdirectory was missed")
			}
			writeFile(t, root, "other/sub/new.go", "package p")
			third := WorktreeToken(ctx, root, "")
			if third == "" || third == second {
				t.Fatal("new nested file was missed")
			}
			if err := os.Remove(filepath.Join(root, "other/sub/new.go")); err != nil {
				t.Fatal(err)
			}
			if got := WorktreeToken(ctx, root, ""); got != second {
				t.Error("removing the nested file did not restore the previous token")
			}
		})
	}
}
