package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
)

// TestIndexForceRebuilds: `recarto index --force` must re-run the full
// resolve even when the graph looks up to date — the explicit heal lever for a
// store damaged outside Recarto's view (e.g. by an aborted run under an older
// binary). Without --force, an unchanged worktree skips resolution.
func TestIndexForceRebuilds(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	writeRepoFile(t, wt, "a.go", "package p\n\nfunc A() {\n\tB()\n}\n")
	writeRepoFile(t, wt, "b.go", "package p\n\nfunc B() {}\n")

	resolved := func() int {
		t.Helper()
		var n int
		if err := a.Store.DB.QueryRow(`SELECT COUNT(*) FROM edges ed
			JOIN files f ON f.id = ed.file_id
			WHERE f.worktree = ? AND ed.kind = 'calls' AND ed.dst_node_id IS NOT NULL`, wt).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	var out bytes.Buffer
	if err := Index(context.Background(), a, &out, nil); err != nil {
		t.Fatal(err)
	}
	if resolved() == 0 {
		t.Fatal("setup: index did not resolve the A->B call")
	}

	// Damage the resolution in a way no freshness check can see.
	if _, err := a.Store.DB.Exec(`UPDATE edges SET dst_node_id = NULL WHERE kind='calls'`); err != nil {
		t.Fatal(err)
	}
	if err := Index(context.Background(), a, &out, nil); err != nil {
		t.Fatal(err)
	}
	if resolved() != 0 {
		t.Fatal("plain index re-resolved an unchanged worktree; --force would be meaningless")
	}

	if err := Index(context.Background(), a, &out, []string{"--force"}); err != nil {
		t.Fatal(err)
	}
	if resolved() == 0 {
		t.Fatal("index --force did not re-resolve")
	}
}

func TestIndexReportsCounts(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	writeRepoFile(t, wt, "a.go", "package p\nfunc A(){}")
	var out bytes.Buffer
	if err := Index(context.Background(), a, &out, nil); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(out.Bytes(), []byte("indexed 1 files, 1 symbols")) {
		t.Errorf("output = %q, want an 'indexed' summary", out.String())
	}
}

func TestIndexReturnsOutputError(t *testing.T) {
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	writeRepoFile(t, a.Git.Worktree, "a.go", "package p\nfunc A(){}")
	reader, writer := io.Pipe()
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if err := Index(t.Context(), a, writer, nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("index to closed pipe returned %v, want io.ErrClosedPipe", err)
	}
}

func TestIndexHelpAndBadFlagsDoNotIndex(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	writeRepoFile(t, wt, "a.go", "package p\nfunc A(){}\n")

	var out bytes.Buffer
	if err := Index(t.Context(), a, &out, []string{"--help"}); err != nil {
		t.Fatalf("Index --help error: %v", err)
	}
	if !bytes.Contains(out.Bytes(), []byte("force")) {
		t.Errorf("Index --help output = %q, want --force documented", out.String())
	}
	for _, bad := range [][]string{{"--bogus"}, {"extra"}} {
		if err := Index(t.Context(), a, io.Discard, bad); err == nil {
			t.Errorf("Index(%v) succeeded, want error", bad)
		}
	}
	var files int
	if err := a.Store.DB.QueryRow(`SELECT COUNT(*) FROM files WHERE worktree=?`, wt).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if files != 0 {
		t.Fatalf("Index --help / bad flags indexed %d files, want 0", files)
	}
}
