package memory

import (
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"
)

// Exercise the first backfill and repeated read-only ranking with a fixed
// question. Add unrelated active rows directly, avoiding write-time dedup
// and compaction so every run has the exact requested cardinality.
func BenchmarkRankedAtCacheBoundary(b *testing.B) {
	b.Setenv("RECARTO_SEMANTIC", "1")
	fixture := readRecallFixture(b)
	for _, size := range []int{maxCachedVectors, maxCachedVectors + 1, 2 * maxCachedVectors, maxBoundedVectors, maxBoundedVectors + 1} {
		b.Run(fmt.Sprint(size), func(b *testing.B) {
			e := benchmarkRecallEngine(b, fixture, len(fixture.Memories))
			if !e.SemanticEnabled() {
				b.Skip("no embeddings")
			}
			ctx := b.Context()
			addSalesNotes(b, e, size-len(fixture.Memories))
			q := RecallQuery{TaskHint: "recarto memory recall", Branch: "master", Limit: 5}
			start := time.Now()
			results, err := e.Ranked(ctx, q)
			cold := time.Since(start)
			if err != nil || len(results) == 0 {
				b.Fatalf("initial ranking returned %d results, err %v", len(results), err)
			}
			var cached int
			if err := e.st.DB.QueryRowContext(ctx, `SELECT count(*) FROM memory_vectors WHERE length(vec)>0`).Scan(&cached); err != nil || cached != size {
				b.Fatalf("expected %d stored vectors, got %d, err %v", size, cached, err)
			}
			b.ReportAllocs()
			for b.Loop() {
				got, err := e.Ranked(ctx, q)
				if err != nil || len(got) != len(results) || got[0].Record.ID != results[0].Record.ID {
					b.Fatalf("warm ranking changed (%d hits, err %v)", len(got), err)
				}
			}
			b.ReportMetric(float64(cold.Microseconds())/1000, "ms/first")
		})
	}
}

func addSalesNotes(t testing.TB, e *Engine, count int) {
	t.Helper()
	_, err := e.st.DB.ExecContext(t.Context(), `
WITH RECURSIVE series(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM series WHERE i<?)
INSERT INTO memories(id,kind,title,body,search_text,created_at,updated_at)
SELECT printf('sale-%06d',i), 'learning', 'Invoice processing',
       printf('Use warehouse %d for the seasonal sales report.',i),
       'invoice processing warehouse seasonal sales report',1,1 FROM series`, count)
	if err != nil {
		t.Fatal(err)
	}
}

func TestVectorCacheRetainsBoundedSnapshotAndSearchesRemainder(t *testing.T) {
	e := newAnchoredStore(t, 0)
	ctx := t.Context()
	addSalesNotes(t, e, maxCachedVectors+1)
	emb := &countingEmbedder{id: "cache-test", vec: []float32{0, 1}}
	e.SetEmbedder(emb)
	last := fmt.Sprintf("sale-%06d", maxCachedVectors+1)
	// Every vector except the last is orthogonal to the query.
	_, err := e.st.DB.ExecContext(ctx, `INSERT INTO memory_vectors(memory_id,model,source_at,vec)
		SELECT id,?,updated_at,? FROM memories WHERE id<>?`, emb.id, encodeVec([]float32{1, 0}), last)
	if err != nil {
		t.Fatal(err)
	}
	read := func() map[string][]float32 {
		t.Helper()
		vectors, err := e.memoryVectors(ctx, KindLearning)
		if err != nil {
			t.Fatal(err)
		}
		return vectors
	}
	initial := read()
	cached := e.vectors.Load()
	if cached == nil || len(cached.vectors) != maxCachedVectors || cached.vectors[last] != nil {
		t.Fatal("one extra record displaced the bounded ID prefix")
	}
	warm := read()
	if len(warm) != maxCachedVectors+1 || !maps.EqualFunc(warm, initial, slices.Equal[[]float32]) {
		t.Fatal("warm vectors differ from first load")
	}
	if got := rankSemantic(emb.vec, warm, 1, nil).ranked; !slices.Equal(got, []string{last}) {
		t.Fatalf("missed result outside the snapshot: %v", got)
	}
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			got, err := e.memoryVectors(ctx, KindLearning)
			if err != nil || len(got) != len(initial) || !slices.Equal(got[last], emb.vec) {
				t.Errorf("incomplete concurrent read: %d vectors, err %v", len(got), err)
			}
		})
	}
	readers.Wait()
	if e.vectors.Load() != cached || len(cached.vectors) != maxCachedVectors || emb.count() != 1 {
		t.Fatal("warm load modified or discarded the published snapshot")
	}
	// A same-timestamp edit in the cached set and deletion outside it
	// must both be visible when the store shrinks back to the limit.
	if _, err := e.st.DB.ExecContext(ctx, `UPDATE memories SET title='changed' WHERE id='sale-000001'`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB.ExecContext(ctx, `DELETE FROM memories WHERE id=?`, last); err != nil {
		t.Fatal(err)
	}
	updated := read()
	if len(updated) != maxCachedVectors || updated[last] != nil || !slices.Equal(updated["sale-000001"], emb.vec) {
		t.Fatal("stale vector after editing or removing a note")
	}
	if emb.count() != 2 || !slices.Equal(cached.vectors["sale-000001"], []float32{1, 0}) {
		t.Fatal("re-encoded unchanged notes or mutated a previous snapshot")
	}
}
