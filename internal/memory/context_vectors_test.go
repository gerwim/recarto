//go:build cgo

package memory

import (
	"context"
	"math"
	"reflect"
	"sync"
	"testing"

	"github.com/gerwim/recarto/internal/embedding/minilm"
	"github.com/gerwim/recarto/internal/store"
)

func contextCount(t *testing.T, e *Engine) int {
	t.Helper()
	var n int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM memory_vectors
		WHERE context_model=? AND length(context_vec)=?`, minilm.ModelID, 4*minilm.Dim).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestContextualWindowAndReuse(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newAnchoredStore(t, contextWindow*3)
	ctx := t.Context()
	q := RecallQuery{TaskHint: "Where should I cache local data?", Limit: 500}
	for _, input := range []RecallQuery{
		{Baseline: true}, {TaskHint: "rule0001"}, {TaskHint: "local cache"},
		{TaskHint: q.TaskHint, LexicalOnly: true}, {Files: []string{"store.go"}},
	} {
		if _, err := e.Ranked(ctx, input); err != nil {
			t.Fatal(err)
		}
	}
	if got := contextCount(t, e); got != 0 {
		t.Fatalf("keywords and hooks populated %d contextual vectors", got)
	}
	got, err := e.Ranked(ctx, q)
	if err != nil || len(got) == 0 {
		t.Fatalf("prose lookup: %d results, %v", len(got), err)
	}
	if n := contextCount(t, e); n != contextWindow {
		t.Fatalf("cached %d, want %d", n, contextWindow)
	}
	// A second connection should read the stored vectors without
	// writing anything, even with no in-process snapshot.
	other, err := store.Open(e.st.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := other.DB.Exec(`CREATE TABLE context_updates(id TEXT);
		CREATE TRIGGER track_context AFTER UPDATE OF context_vec ON memory_vectors BEGIN
		INSERT INTO context_updates VALUES(NEW.memory_id); END;`); err != nil {
		t.Fatal(err)
	}
	reopened := New(other, nil, e.clk)
	again, err := reopened.Ranked(ctx, q)
	if err != nil || !reflect.DeepEqual(got, again) {
		t.Fatalf("restart changed results: %v", err)
	}
	checkWrites := func(want int) {
		t.Helper()
		var n int
		if err := e.st.DB.QueryRow("SELECT count(*) FROM context_updates").Scan(&n); err != nil || n != want {
			t.Fatalf("context writes %d, want %d, %v", n, want, err)
		}
	}
	checkWrites(0)
	if _, err := e.st.DB.Exec(`UPDATE memory_vectors SET context_model='retired'
		WHERE memory_id=(SELECT min(memory_id) FROM memory_vectors WHERE context_model IS NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Ranked(ctx, q); err != nil {
		t.Fatal(err)
	}
	checkWrites(1)
	if n := contextCount(t, e); n != contextWindow {
		t.Fatalf("mismatched model was not refreshed: %d", n)
	}
}

func TestContextualScoresRespectScopeAndEdits(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newAnchoredStore(t, 1)
	const id = "rule0000"
	ctx := t.Context()
	q := RecallQuery{TaskHint: "What can be stored in a local cache?"}
	similarity := func() float64 {
		t.Helper()
		if _, err := e.memoryVectors(ctx, ""); err != nil {
			t.Fatal(err)
		}
		s, ok := e.contextScores(ctx, q, []string{id})[id]
		if !ok {
			t.Fatal("missing contextual score")
		}
		return s
	}
	before := similarity()
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if e.contextScores(cancelled, q, []string{id}) != nil {
		t.Error("cancelled lookup returned scores")
	}
	if got := e.contextScores(ctx, RecallQuery{TaskHint: q.TaskHint, Kind: KindBug}, []string{id}); len(got) != 0 {
		t.Fatal("wrong kind was rescored")
	}
	if _, err := e.st.DB.Exec(`UPDATE memories SET body='Preheat the oven and let the dough rise' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if n := contextCount(t, e); n != 0 {
		t.Fatal("same-clock edit kept cached vector")
	}
	if after := similarity(); after >= before-.1 {
		t.Errorf("stale comparison: before %.3f, after %.3f", before, after)
	}
	if _, err := e.st.DB.Exec(`UPDATE memories SET status='superseded' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if got := e.contextScores(ctx, q, []string{id}); len(got) != 0 {
		t.Fatal("superseded note was rescored")
	}
}

func TestContextualConcurrentBackfill(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newAnchoredStore(t, 3)
	ctx := t.Context()
	q := RecallQuery{TaskHint: "use a local cache"}
	ids := []string{"rule0000", "rule0001", "rule0002"}
	if _, err := e.memoryVectors(ctx, ""); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var scores [4]map[string]float64
	for i := range scores {
		wg.Go(func() { scores[i] = e.contextScores(ctx, q, ids) })
	}
	wg.Wait()
	for _, result := range scores {
		if len(result) != len(ids) || !reflect.DeepEqual(result, scores[0]) || math.IsNaN(result[ids[0]]) {
			t.Errorf("inconsistent scores: %v", result)
		}
	}
	if n := contextCount(t, e); n != len(ids) {
		t.Fatalf("cached %d entries", n)
	}
}

func TestFastModeSkipsContextualPass(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "fast")
	e := newAnchoredStore(t, 1)
	results, err := e.Ranked(t.Context(), RecallQuery{TaskHint: "use the local cache"})
	if err != nil || len(results) != 1 || results[0].Signals["semantic"] == 0 {
		t.Fatalf("fast model unavailable: %v %v", results, err)
	}
	if n := contextCount(t, e); n != 0 {
		t.Fatalf("fast path cached %d contextual vectors", n)
	}
}

func TestLongNoteMultiChunkReuseAndTailRescue(t *testing.T) {
	if minilm.Default() == nil {
		t.Skip("minilm asset unavailable")
	}
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newAnchoredStore(t, 1)
	const id = "rule0000"
	ctx := t.Context()

	leadOnly := "Gateway service deployment overview and rollout checklist. " +
		" Operators verify health probes, container tags, and metrics dashboards across regions during routine maintenance windows."
	for len(leadOnly) < longContextBodyBytes+200 {
		leadOnly += " Routine status checks verify dashboard metrics and region health indicators."
	}
	withTailAnswer := leadOnly + "\n\nFix: drain active WebSocket connections before rotating the TLS certificate so handshakes do not stall."

	setBody := func(body string) {
		t.Helper()
		if _, err := e.st.DB.Exec(`UPDATE memories SET title='Gateway rollout notes', body=? WHERE id=?`, body, id); err != nil {
			t.Fatal(err)
		}
	}

	q := RecallQuery{TaskHint: "Why do WebSocket handshakes stall when rotating the TLS certificate?"}
	setBody(leadOnly)
	if _, err := e.memoryVectors(ctx, ""); err != nil {
		t.Fatal(err)
	}
	leadScore := e.contextScores(ctx, q, []string{id})[id]

	setBody(withTailAnswer)
	if _, err := e.memoryVectors(ctx, ""); err != nil {
		t.Fatal(err)
	}
	tailScore := e.contextScores(ctx, q, []string{id})[id]
	if tailScore <= leadScore+0.05 {
		t.Fatalf("expected multi-chunk tail boost: lead=%.3f tail=%.3f", leadScore, tailScore)
	}

	var modelID string
	var blobBytes int
	if err := e.st.DB.QueryRow(`SELECT context_model, length(context_vec) FROM memory_vectors WHERE memory_id=?`, id).Scan(&modelID, &blobBytes); err != nil {
		t.Fatal(err)
	}
	vecBytes := 4 * minilm.Dim
	if modelID != contextChunkModelID || blobBytes < 2*vecBytes || blobBytes%vecBytes != 0 {
		t.Fatalf("unexpected chunk vector cache: model=%q bytes=%d", modelID, blobBytes)
	}

	other, err := store.Open(e.st.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	if _, err := other.DB.Exec(`CREATE TABLE chunk_updates(id TEXT);
		CREATE TRIGGER track_chunks AFTER UPDATE OF context_vec ON memory_vectors BEGIN
		INSERT INTO chunk_updates VALUES(NEW.memory_id); END;`); err != nil {
		t.Fatal(err)
	}
	reopened := New(other, nil, e.clk)
	reused := reopened.contextScores(ctx, q, []string{id})[id]
	if math.Abs(reused-tailScore) > 1e-6 {
		t.Fatalf("reopened score %.6f != %.6f", reused, tailScore)
	}
	var writes int
	if err := other.DB.QueryRow(`SELECT count(*) FROM chunk_updates`).Scan(&writes); err != nil || writes != 0 {
		t.Fatalf("expected 0 cache rewrites on warm read, got %d (%v)", writes, err)
	}
}
