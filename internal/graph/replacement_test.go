//go:build linux || darwin

package graph

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestReconcilePreservedTimestamp(t *testing.T) {
	for _, mode := range []string{"dirty", "untracked", "outside-git"} {
		t.Run(mode, func(t *testing.T) {
			e, root, ctx := newTestEngine(t), t.TempDir(), t.Context()
			const path = "src/change.go"
			full := filepath.Join(root, path)
			if mode != "outside-git" {
				gitInit(t, root)
			}
			if mode == "dirty" {
				writeFile(t, root, path, "package p\nfunc Start(){}")
				if out, err := exec.Command("git", "-C", root, "add", path).CombinedOutput(); err != nil {
					t.Fatalf("git add: %v\n%s", err, out)
				}
			}
			when := time.Unix(1_700_000_000, 0)
			replace := func(name string) os.FileInfo {
				t.Helper()
				tmp := full + ".new"
				writeFile(t, root, path+".new", "package p\nfunc "+name+"(){}")
				if err := os.Chtimes(tmp, when, when); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(tmp, full); err != nil {
					t.Fatal(err)
				}
				info, err := os.Stat(full)
				if err != nil {
					t.Fatal(err)
				}
				return info
			}
			check := func(name string) string {
				t.Helper()
				token := WorktreeToken(ctx, root, "")
				if (token == "") != (mode == "outside-git") {
					t.Fatalf("unexpected token %q", token)
				}
				if err := e.ReconcileIfStale(ctx, root, NewSource(root), token); err != nil {
					t.Fatal(err)
				}
				if ok, err := e.HasSymbol(ctx, root, path, name); err != nil || !ok {
					t.Errorf("missing %s after ordinary refresh: %v", name, err)
				}
				// Listing the same files again must not read any of them.
				if err := e.Reconcile(ctx, root, failedReadSource{NewSource(root)}); err != nil {
					t.Fatalf("unchanged file reread: %v", err)
				}
				return token
			}
			before := replace("First")
			token := check("First")
			after := replace("Other")
			if os.SameFile(before, after) || before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
				t.Fatal("expected new inode with matching size and mtime")
			}
			if next := check("Other"); token != "" && next == token {
				t.Error("unchanged Git token after replacement")
			}
			if ok, err := e.HasSymbol(ctx, root, path, "First"); err != nil || ok {
				t.Errorf("old symbol after replacement: %v, %v", ok, err)
			}
			replace("Third")
			if err := e.ReindexEditedFile(ctx, root, path); err != nil {
				t.Fatal(err)
			}
			if err := e.Reconcile(ctx, root, failedReadSource{NewSource(root)}); err != nil {
				t.Fatalf("file reread after post-edit hook: %v", err)
			}
			if ok, err := e.HasSymbol(ctx, root, path, "Third"); err != nil || !ok {
				t.Errorf("missing hook edit: %v, %v", ok, err)
			}
		})
	}
}
