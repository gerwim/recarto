package graph

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// newTestEngine builds a graph engine over a fresh temp store.
func newTestEngine(t testing.TB) *Engine {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	e, err := New(st, ledger.New(st), clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	return e
}

// indexedWorktree writes real files so snippet and graph queries see the
// same source, and returns a fully resolved graph ready for edit tests.
func indexedWorktree(t *testing.T, files map[string][]byte) (*Engine, string) {
	t.Helper()
	e := newTestEngine(t)
	wt := t.TempDir()
	for path, src := range files {
		writeFile(t, wt, path, string(src))
		if err := e.IndexFile(t.Context(), wt, path, src, 1, int64(len(src))); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	return e, wt
}

func TestNewEngine(t *testing.T) {
	e := newTestEngine(t)
	if e.reg == nil {
		t.Fatal("registry not built")
	}
}

func TestEnclosing(t *testing.T) {
	// Deliberately shuffled, with equal starts, equal ends and coincident
	// declarations. Equal spans must never form a parent cycle.
	spans := indexSpans([]parse.Symbol{
		{StartByte: 10, EndByte: 40}, {StartByte: 50, EndByte: 60},
		{StartByte: 2, EndByte: 100}, {StartByte: 10, EndByte: 20},
		{StartByte: 10, EndByte: 40}, {StartByte: 55, EndByte: 60},
	})
	for i, want := range []int{2, 2, -1, 0, 2, 1} {
		if got := spans.parent[i]; got != want {
			t.Errorf("parent[%d] = %d, want %d", i, got, want)
		}
	}
	for b, want := range map[uint]int{1: -1, 2: 2, 10: 3, 19: 3, 20: 0, 40: 2, 50: 1, 55: 5, 60: 2, 99: 2, 100: -1} {
		if got := spans.enclosing(b); got != want {
			t.Errorf("enclosing(%d) = %d, want %d", b, got, want)
		}
	}
}
