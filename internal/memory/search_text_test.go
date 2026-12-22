package memory

import (
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/syncwire"
)

func TestBuildSearchTextExpandsAndSplits(t *testing.T) {
	st := BuildSearchText("Fix authCfg bug", "the db connection", []Ref{
		{Type: RefFile, Value: "internal/auth/session.go"},
	})
	for _, want := range []string{"auth", "cfg", "config", "database", "session"} {
		if !strings.Contains(st, want) {
			t.Errorf("search_text missing %q: %q", want, st)
		}
	}
}

func TestBugDiagnosisTracksCanonicalContent(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1000)))
	ctx := t.Context()
	check := func(query, want string) {
		t.Helper()
		hits, err := e.lex.Search(ctx, query, "", 10)
		if err != nil {
			t.Fatal(err)
		}
		if want == "" && len(hits) == 0 {
			return
		}
		if len(hits) != 1 || hits[0].ID != want {
			t.Fatalf("lexical query %q: %+v, want %q", query, hits, want)
		}
	}
	im := ImportMemory{
		ID: "in", Kind: KindBug, Title: "Project missing", Body: "Deployment job does not find the solution in the right folder",
		CreatedAt: 1, Extra: map[string]any{"root_cause": "StaleWorkspace", "other": "unrelatedmeta"},
	}
	if _, _, err := e.ImportMemory(ctx, im); err != nil {
		t.Fatal(err)
	}
	check("staleworkspace", "in")
	check("unrelatedmeta", "")

	rec := syncwire.Record{
		ID: "sync", Kind: "bug", Title: "Timeout", Body: "Payment never settles after the customer completes the transfer",
		CreatedAt: 10, UpdatedAt: 20, Extra: map[string]any{"root_cause": "LedgerDeadlock"},
	}
	apply := func() {
		t.Helper()
		if _, id, err := e.SyncApply(ctx, rec); err != nil || id != "sync" {
			t.Fatalf("sync returned id=%q, %v", id, err)
		}
	}
	apply()
	check("ledgerdeadlock", "sync")
	rec.UpdatedAt = 30
	rec.Extra["root_cause"] = "BrokenConsumer"
	apply()
	check("ledgerdeadlock", "")
	check("brokenconsumer", "sync")
	rec.UpdatedAt = 25
	rec.Refs = []syncwire.Ref{{Type: "symbol", Value: "FinalizeTransfer"}}
	rec.Extra["root_cause"] = "StaleCause"
	apply()
	check("brokenconsumer", "sync")
	check("stalecause", "")
	check("finalizetransfer", "sync")
	rec.ID = "alias"
	rec.Refs = []syncwire.Ref{{Type: "file", Value: "listener.go"}}
	apply()
	check("brokenconsumer", "sync")
	check("stalecause", "")
	check("listener", "sync")
}

func TestBugDiagnosisChangedDuringInference(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(123)))
	ctx := t.Context()
	msg := "Transaction hung"
	id, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindBug, Title: msg, Body: msg, Extra: map[string]any{"root_cause": "Lock order", "other": "ignored"},
	})
	if err != nil {
		t.Fatal(err)
	}
	emb := &countingEmbedder{id: "local", vec: []float32{1, 0}}
	e.SetEmbedder(editDuringEmbedding{Embedder: emb, edit: func() {
		if _, err := e.st.DB.ExecContext(ctx, `UPDATE memories SET extra='{"root_cause":"Leaked lock"}' WHERE id=?`, id); err != nil {
			t.Fatal(err)
		}
	}})
	if _, err := e.memoryVectors(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_vectors WHERE memory_id=?`, id).Scan(&n); err != nil || n != 0 {
		t.Fatalf("obsolete diagnosis persisted, rows=%d, %v", n, err)
	}
	if _, err := e.memoryVectors(ctx, ""); err != nil {
		t.Fatal(err)
	}
	if len(emb.calls) != 2 || emb.calls[0] != msg+"\nLock order" || emb.calls[1] != msg+"\nLeaked lock" {
		t.Fatalf("embedded %q", emb.calls)
	}
}
