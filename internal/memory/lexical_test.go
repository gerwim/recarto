package memory

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/store/storetest"
)

func newTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { storetest.Close(t, st) })
	return st
}

func TestFTSLexicalIndexAndSearch(t *testing.T) {
	st := newTestStore(t)
	ctx := context.Background()
	lex := NewFTSLexical(st)

	docs := map[string]string{
		"a": "auth token refresh leaks goroutine on error",
		"b": "markdown export renders to stdout",
		"c": "auth session config database connection",
	}
	for id, txt := range docs {
		if err := st.WriteTx(ctx, func(c store.Conn) error {
			return lex.Index(ctx, c, id, txt)
		}); err != nil {
			t.Fatal(err)
		}
	}

	res, err := lex.Search(ctx, "auth token", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) == 0 {
		t.Fatal("expected lexical matches for 'auth token'")
	}
	if res[0].ID != "a" {
		t.Errorf("top match = %q, want \"a\"", res[0].ID)
	}
	if res[0].Score < res[len(res)-1].Score {
		t.Errorf("scores not descending: %+v", res)
	}

	// Delete then re-search: "b" gone.
	if err := st.WriteTx(ctx, func(c store.Conn) error {
		return lex.Delete(ctx, c, "b")
	}); err != nil {
		t.Fatal(err)
	}
	res, _ = lex.Search(ctx, "markdown export", "", 10)
	for _, r := range res {
		if r.ID == "b" {
			t.Error("deleted doc b still returned")
		}
	}
}

func TestLexicalKindFilterPrecedesCandidateLimit(t *testing.T) {
	// All the short learning notes score higher than the single long bug.
	// They must not exhaust the candidate window of a bug-only search.
	e := newAnchoredStore(t, defaultLimit+1)
	ctx := t.Context()
	bug, _, _, err := e.Record(ctx, NewMemory{Kind: KindBug, Title: "Cache",
		Body: "The request handler may persist stale profile information after a second write. Clear state when the context deadline elapses and retry loading the datastore from disk."})
	if err != nil {
		t.Fatal(err)
	}
	got, err := e.Ranked(ctx, RecallQuery{TaskHint: "cache", Kind: KindBug, Limit: 1, LexicalOnly: true})
	if err != nil || len(got) != 1 || got[0].Record.ID != bug || got[0].Signals["lexical"] != 1 {
		t.Fatalf("bug omitted or ranked behind another kind: %v, %v", got, err)
	}
}

func TestLexicalTieAtLimitIsStableAcrossInsertionOrders(t *testing.T) {
	for _, ids := range [][]string{{"a", "b", "c"}, {"c", "b", "a"}} {
		st := newTestStore(t)
		lex := NewFTSLexical(st)
		ctx := t.Context()
		for _, id := range ids {
			if err := lex.Index(ctx, st.DB, id, "worker retry"); err != nil {
				t.Fatal(err)
			}
		}
		got, err := lex.Search(ctx, "retry", "", 2)
		if err != nil || len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
			t.Fatalf("insertion order %v: got %v, %v", ids, got, err)
		}
	}
}
