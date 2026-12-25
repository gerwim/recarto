package graph

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReconcileIndexesChangedAndRemovesDeleted(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "a.go", "package p\nfunc A(){}")
	writeFile(t, wt, "sub/b.go", "package q\nfunc B(){}")
	writeFile(t, wt, "notes.md", "ignore me")

	src := FSSource{Root: wt}
	if err := e.Reconcile(ctx, wt, src); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, e, "files", wt); got != 2 { // a.go, sub/b.go; not notes.md
		t.Fatalf("files = %d, want 2", got)
	}

	// Delete b.go, change a.go; reconcile must drop b and reindex a only.
	if err := os.Remove(filepath.Join(wt, "sub/b.go")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, wt, "a.go", "package p\nfunc A(){}\nfunc C(){}")
	if err := e.Reconcile(ctx, wt, src); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, e, "files", wt); got != 1 {
		t.Errorf("files = %d, want 1 after delete", got)
	}
	if got := countRows(t, e, "nodes", wt); got != 2 { // A, C in a.go
		t.Errorf("nodes = %d, want 2", got)
	}
}

func TestReconcileIfStaleSkipsWhenTokenUnchanged(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	src := &mutMemSource{files: map[string]string{"a.go": "package p\nfunc A(){}"}}
	if err := e.ReconcileIfStale(ctx, "/wt", src, "tok-1"); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, e, "nodes", "/wt"); got != 1 {
		t.Fatalf("nodes = %d, want 1", got)
	}
	// Add a symbol but reuse the SAME token -> must skip (B not indexed).
	src.files["a.go"] = "package p\nfunc A(){}\nfunc B(){}"
	if err := e.ReconcileIfStale(ctx, "/wt", src, "tok-1"); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, e, "nodes", "/wt"); got != 1 {
		t.Errorf("nodes = %d, want 1 (stale-gate should have skipped)", got)
	}
	// New token -> reconciles, picks up B.
	if err := e.ReconcileIfStale(ctx, "/wt", src, "tok-2"); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, e, "nodes", "/wt"); got != 2 {
		t.Errorf("nodes = %d, want 2 after token change", got)
	}
}

// mutMemSource is a mutable in-memory Source (its files map can change between
// reconciles to simulate edits).
type mutMemSource struct{ files map[string]string }

func (m *mutMemSource) List() ([]FileEntry, error) {
	var out []FileEntry
	for p, c := range m.files {
		out = append(out, FileEntry{Path: p, Mtime: int64(len(c)), Size: int64(len(c))})
	}
	return out, nil
}
func (m *mutMemSource) Read(p string) ([]byte, error) { return []byte(m.files[p]), nil }

type failedReadSource struct{ Source }

func (failedReadSource) Read(string) ([]byte, error) { return nil, os.ErrPermission }

type oneStatSource struct {
	FileEntry
	text string
}

func (s *oneStatSource) List() ([]FileEntry, error)  { return []FileEntry{s.FileEntry}, nil }
func (s *oneStatSource) Read(string) ([]byte, error) { return []byte(s.text), nil }

func TestReconcileChecksStatChangesIndependently(t *testing.T) {
	e, ctx := newTestEngine(t), t.Context()
	const wt = "/wt"
	src := &oneStatSource{FileEntry: FileEntry{Path: "a.go", Mtime: 1, Size: 24}}
	check := func(name string, st sourceStat) {
		t.Helper()
		src.stat = st
		src.text = "package p\nfunc " + name + "(){}"
		if int64(len(src.text)) != src.Size {
			t.Fatal("expected same-size input")
		}
		if err := e.Reconcile(ctx, wt, src); err != nil {
			t.Fatal(err)
		}
		if ok, err := e.HasSymbol(ctx, wt, src.Path, name); err != nil || !ok {
			t.Fatalf("missing %s after stat changed to %+v: %v", name, st, err)
		}
		if err := e.Reconcile(ctx, wt, failedReadSource{src}); err != nil {
			t.Fatalf("failed to record %+v after checking %s: %v", st, name, err)
		}
	}
	check("First", sourceStat{})                     // Older store or portable source.
	check("Other", sourceStat{inode: 11, ctime: 20}) // First listing with both fields.
	check("Third", sourceStat{inode: 11, ctime: 21}) // In-place edit with restored mtime.
	check("Final", sourceStat{inode: 12, ctime: 21}) // Replacement within one clock tick.
	check("Final", sourceStat{inode: 12, ctime: 22}) // Metadata changed without a source edit.
	check("First", sourceStat{})                     // Returning to a portable source.
}

func TestReconcileIfStaleForceChecksContent(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	const wt = "/wt"
	src := &mutMemSource{files: map[string]string{
		"changed.go": "package p\nfunc Start(){}",
		"stable.go":  "package p\nfunc Stable(){}",
	}}
	node := func(name string) string {
		t.Helper()
		var id string
		if err := e.st.DB.QueryRowContext(ctx, `SELECT id FROM nodes WHERE name=?`, name).Scan(&id); err != nil {
			t.Fatalf("find %s: %v", name, err)
		}
		return id
	}
	if err := e.ReconcileIfStale(ctx, wt, src, "token"); err != nil {
		t.Fatal(err)
	}
	node("Start")
	stable := node("Stable")
	// This source reports size and mtime from the length. Replacing
	// five bytes leaves both fields and the checkout token unchanged.
	src.files["changed.go"] = "package p\nfunc Ready(){}"
	if err := e.ReconcileIfStale(ctx, wt, src, "token", WithForce()); err != nil {
		t.Fatal(err)
	}
	node("Ready")
	if countRows(t, e, "nodes", wt) != 2 || node("Stable") != stable {
		t.Fatal("expected only the changed file to be replaced")
	}

	// A failed forced verification must not let the next normal refresh
	// publish an unchecked file under the old token.
	src.files["changed.go"] = "package p\nfunc Retry(){}"
	if err := e.ReconcileIfStale(ctx, wt, failedReadSource{src}, "token", WithForce()); err == nil {
		t.Fatal("forced read should fail")
	}
	if e.graphFresh(ctx, wt, "token") {
		t.Fatal("interrupted verification marked current")
	}
	if err := e.ReconcileIfStale(ctx, wt, src, "token"); err != nil {
		t.Fatal(err)
	}
	node("Retry")
	if !e.graphFresh(ctx, wt, "token") || node("Stable") != stable {
		t.Fatal("recovery did not complete with the same unchanged declaration")
	}
}

// TestReconcileSkipsUnchangedContentOnMtimeChange proves the content-hash
// fast-path: when only mtime changes but content is identical, the file is NOT
// re-indexed (its node ids stay stable, since IndexFile deletes+reinserts).
func TestReconcileSkipsUnchangedContentOnMtimeChange(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "a.go", "package p\nfunc A(){}")
	src := FSSource{Root: wt}
	if err := e.Reconcile(ctx, wt, src); err != nil {
		t.Fatal(err)
	}
	var id1 string
	if err := e.st.DB.QueryRow(`SELECT id FROM nodes WHERE name='A'`).Scan(&id1); err != nil {
		t.Fatal(err)
	}
	// Bump only mtime (content unchanged) -> reconcile must skip re-indexing.
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(filepath.Join(wt, "a.go"), future, future); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(ctx, wt, src); err != nil {
		t.Fatal(err)
	}
	var id2 string
	if err := e.st.DB.QueryRow(`SELECT id FROM nodes WHERE name='A'`).Scan(&id2); err != nil {
		t.Fatal(err)
	}
	if id1 != id2 {
		t.Errorf("node re-indexed on mtime-only change (id %s -> %s); hash fast-path failed", id1, id2)
	}
	var mtime int64
	if err := e.st.DB.QueryRow(`SELECT mtime FROM files WHERE path='a.go'`).Scan(&mtime); err != nil {
		t.Fatal(err)
	}
	entries, err := src.List()
	if err != nil || len(entries) != 1 {
		t.Fatalf("list: %v %v", entries, err)
	}
	if mtime != entries[0].Mtime {
		t.Errorf("stored mtime %d not refreshed to %d; the next reconcile re-hashes the file", mtime, entries[0].Mtime)
	}
}
