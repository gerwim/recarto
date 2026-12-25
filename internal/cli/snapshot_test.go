package cli

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/snapshot"
)

// worktreeFakeGit is like fakeGit but returns a real writable directory as the
// worktree root so that snapshot export can create .recarto/memory.jsonl there.
type worktreeFakeGit struct {
	branch   string
	worktree string // real writable temp dir
}

func (f worktreeFakeGit) Run(args ...string) (string, error) {
	has := func(s string) bool {
		for _, a := range args {
			if a == s {
				return true
			}
		}
		return false
	}
	switch {
	case args[0] == "rev-parse" && has("--git-common-dir") && has("--path-format=absolute"):
		return f.worktree + "/.git", nil
	case args[0] == "rev-parse" && has("--show-toplevel"):
		return f.worktree, nil
	case args[0] == "symbolic-ref":
		return f.branch, nil
	case args[0] == "rev-list":
		return "rootsha0000", nil
	}
	return "", fmt.Errorf("unexpected git args: %v", args)
}

// newTestAppWithWorktree builds an App whose Git.Worktree is a real temp dir.
func newTestAppWithWorktree(t *testing.T, branch string) *app.App {
	t.Helper()
	worktree := t.TempDir()
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	a, err := app.Open(app.Config{
		CWD:    worktree,
		Runner: worktreeFakeGit{branch: branch, worktree: worktree},
		Clock:  clock.NewFake(time.UnixMilli(1_700_000_000_000)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	return a
}

func TestSnapshotExportThenImport(t *testing.T) {
	ctx := context.Background()
	// Use a real writable worktree so the export can write .recarto/memory.jsonl.
	a := newTestAppWithWorktree(t, "main")
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "L", Body: "shareable learning about queues",
	}); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := Snapshot(ctx, a, &buf, []string{"export"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(a.Git.Worktree, ".recarto", "memory.jsonl")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("snapshot file not written: %v", err)
	}
	if !strings.Contains(buf.String(), "exported 1 memories") {
		t.Fatalf("export should report a count of 1, got: %s", buf.String())
	}
	// Re-importing into the same store: the id already exists → 1 skipped.
	buf.Reset()
	if err := Snapshot(ctx, a, &buf, []string{"import"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "1 skipped") {
		t.Fatalf("re-import of same store should skip 1, got: %s", buf.String())
	}
}

func TestSnapshotUsageError(t *testing.T) {
	ctx := context.Background()
	a := newTestApp(t, "main")
	var buf bytes.Buffer
	if err := Snapshot(ctx, a, &buf, nil); err == nil {
		t.Fatal("expected usage error with no subcommand")
	}
	if err := Snapshot(ctx, a, &buf, []string{"bogus"}); err == nil {
		t.Fatal("expected error for unknown subcommand")
	}
}

func TestSnapshotRejectsLinksOutsideWorktree(t *testing.T) {
	const content = `{"id":"outside","kind":"decision","body":"not part of this project"}`
	for _, component := range []string{"directory", "file"} {
		t.Run(component, func(t *testing.T) {
			a := newTestAppWithWorktree(t, "main")
			dir := filepath.Join(a.Git.Worktree, ".recarto")
			external := t.TempDir()
			target := filepath.Join(external, "memory.jsonl")
			if err := os.WriteFile(target, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			from, to := external, dir
			if component == "file" {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				from, to = target, filepath.Join(dir, "memory.jsonl")
			}
			if err := os.Symlink(from, to); err != nil {
				t.Skipf("symlink unavailable: %v", err)
			}
			ctx := t.Context()
			if err := Snapshot(ctx, a, &bytes.Buffer{}, []string{"import"}); err == nil {
				t.Error("followed link during explicit import")
			}
			if _, err := snapshot.SyncOnSessionStart(ctx, a.Engine, a.Git.Worktree); err == nil {
				t.Error("followed link during automatic import")
			}
			if r, err := a.Engine.GetByID(ctx, "outside"); err != nil || r != nil {
				t.Errorf("imported external record: %+v, %v", r, err)
			}
			if err := Snapshot(ctx, a, &bytes.Buffer{}, []string{"export"}); err == nil {
				t.Error("followed link during export")
			}
			if after, err := os.ReadFile(target); err != nil || string(after) != content {
				t.Errorf("external file changed: %q, %v", after, err)
			}
		})
	}
}

func TestSnapshotFailureKeepsPreviousFile(t *testing.T) {
	a := newTestAppWithWorktree(t, "main")
	dir := filepath.Join(a.Git.Worktree, ".recarto")
	path := filepath.Join(dir, "memory.jsonl")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := Snapshot(ctx, a, &bytes.Buffer{}, []string{"export"}); err == nil {
		t.Fatal("cancelled export succeeded")
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != "previous" {
		t.Fatalf("previous snapshot changed: %q, %v", after, err)
	}
}
