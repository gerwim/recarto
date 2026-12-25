package graph

import (
	"strings"
	"testing"
)

func TestRestoredCheckoutAfterUnstampedWrite(t *testing.T) {
	// Git reports the same clean state after an undo. An intervening
	// write to the graph must not leave the original token attached.
	const path = "service.go"
	for _, event := range []string{"hook", "deferred", "missing status", "earlier status", "edit undone during resolve"} {
		t.Run(event, func(t *testing.T) {
			e, root, ctx := newTestEngine(t), t.TempDir(), t.Context()
			gitInit(t, root)
			writeFile(t, root, path, "package p\nfunc Original(){}\n")
			gitRun(t, root, "add", path)
			gitRun(t, root, "commit", "-qm", "first")
			src := NewSource(root)
			clean := WorktreeToken(ctx, root, "")
			if clean == "" {
				t.Fatal("missing initial Git state")
			}
			if event != "earlier status" && event != "edit undone during resolve" {
				if err := e.ReconcileIfStale(ctx, root, src, clean); err != nil {
					t.Fatal(err)
				}
				if !e.graphFresh(ctx, root, clean) {
					t.Fatal("initial build should be current")
				}
			}
			writeFile(t, root, path, "package p\nfunc TemporaryEdit(){}\n")
			var err error
			switch event {
			case "hook":
				err = e.ReindexEditedFile(ctx, root, path)
			case "deferred":
				// The edit arrived while the per-worktree lock was held.
				err = e.markDeferred(root)
				if err == nil {
					err = e.takeDeferred(ctx, root)
				}
			case "missing status":
				err = e.ReconcileIfStale(ctx, root, src, "")
			case "edit undone during resolve":
				// Both status checks see a clean checkout, but the edit
				// existed for the entire listing, parsing and write.
				undo := &restoreProgress{restore: func() { gitRun(t, root, "restore", path) }}
				err = e.ReconcileIfStale(ctx, root, src, clean, WithProgress(undo))
				if undo.restore != nil {
					t.Fatal("resolve did not start")
				}
			case "earlier status":
				// The working copy changed after status and before the listing.
				err = e.ReconcileIfStale(ctx, root, src, clean)
			}
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := e.HasSymbol(ctx, root, path, "TemporaryEdit"); err != nil || !ok {
				t.Fatalf("edit not indexed: %v", err)
			}
			gitRun(t, root, "restore", path)
			if token := WorktreeToken(ctx, root, ""); token != clean {
				t.Fatal("undo did not restore the clean Git state")
			}
			if e.graphFresh(ctx, root, clean) {
				t.Error("original Git token certifies a different graph after undo")
			}
			if err := e.ReconcileIfStale(ctx, root, src, clean); err != nil {
				t.Fatal(err)
			}
			if ok, err := e.HasSymbol(ctx, root, path, "Original"); err != nil || !ok {
				t.Errorf("original definition missing after undo: %v", err)
			}
			if ok, err := e.HasSymbol(ctx, root, path, "TemporaryEdit"); err != nil || ok {
				t.Errorf("edited definition still indexed after undo: %v", err)
			}
			if !e.graphFresh(ctx, root, clean) {
				t.Error("could not restore the unchanged fast path")
			}
		})
	}
}

type restoreProgress struct {
	noopProgress
	restore func()
}

func (p *restoreProgress) Phase(name string) {
	if p.restore != nil && strings.HasPrefix(name, "resolving references") {
		p.restore()
		p.restore = nil
	}
}
