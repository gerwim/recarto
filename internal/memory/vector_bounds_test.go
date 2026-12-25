package memory

import (
	"context"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
)

// Check both the enclosure and what recall actually sees, including the
// lexical scores outside the top k. Use some adjacent floats and exact ties.
func TestVectorBoundsMatchExhaustiveRanking(t *testing.T) {
	rng := rand.New(rand.NewPCG(21, 8))
	unit := func() []float32 {
		v := make([]float32, boundDimensions)
		for i := range v {
			v[i] = rng.Float32() - .5
		}
		norm := float32(vectorNorm(v))
		for i := range v {
			v[i] /= norm
		}
		return v
	}
	vectors := map[string][]float32{}
	var ids []string
	for i := range 1024 {
		id := fmt.Sprintf("%04d", i)
		v := unit()
		if i%4 != 0 {
			v = slices.Clone(vectors[ids[i-1]])
			if i%4 == 1 {
				v[0] = math.Nextafter32(v[0], 1)
			}
		}
		vectors[id] = v
		ids = append(ids, id)
	}
	bounds := buildVectorBounds(ids, vectors)
	for trial := range 12 {
		query := unit()
		if trial == 0 {
			query = vectors[ids[0]]
		}
		norm := vectorNorm(query)
		for i, id := range ids {
			lo, hi := bounds[i].interval(query, norm)
			if score := dotProduct(query, vectors[id]); !(lo <= score && score <= hi) {
				t.Fatalf("%s: %g outside [%g,%g]", id, score, lo, hi)
			}
		}
		lex := []LexResult{{ID: ids[12]}, {ID: ids[345]}, {ID: "missing"}}
		for _, k := range []int{1, 2, 7, 50, 500, 1023} {
			candidates := bounds.candidates(t.Context(), vectorRequest{query: query, limit: k, lexical: lex})
			kept := map[string][]float32{}
			for _, id := range candidates {
				kept[id] = vectors[id]
			}
			got := rankSemantic(query, kept, k, lex)
			want := rankSemantic(query, vectors, k, lex)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("trial %d k=%d: compact search changed ranks or evidence", trial, k)
			}
			if k == 1 && len(kept) > len(vectors)/2 {
				t.Fatal("failed to prune distant candidates")
			}
		}
	}
}

func TestVectorBoundsFallBackSafely(t *testing.T) {
	ids := []string{"a", "b", "c"}
	v := make([]float32, boundDimensions)
	v[0] = 1
	bounds := buildVectorBounds(ids, map[string][]float32{"a": v, "b": v, "c": v})
	request := vectorRequest{query: v, limit: 1}
	if got := bounds.candidates(t.Context(), request); !slices.Equal(got, ids) {
		t.Fatal("pruned a tie")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got := bounds.candidates(ctx, request); got != nil {
		t.Fatal("used cancelled request")
	}
	for _, bad := range []float32{0, 3, float32(math.NaN()), float32(math.Inf(1))} {
		invalid := slices.Clone(v)
		invalid[0] = bad
		if buildVectorBounds(ids[:1], map[string][]float32{"a": invalid}) != nil {
			t.Fatalf("encoded invalid row %g", bad)
		}
		request.query = invalid
		if got := bounds.candidates(t.Context(), request); got != nil {
			t.Fatalf("used invalid query %g", bad)
		}
	}
	if buildVectorBounds(ids[:1], map[string][]float32{"a": {1}}) != nil {
		t.Fatal("encoded another dimension")
	}
	for _, k := range []int{-1, 0, len(ids), math.MaxInt} {
		if bounds.candidates(t.Context(), vectorRequest{query: v, limit: k}) != nil {
			t.Fatalf("unexpected pruning for limit %d", k)
		}
	}
}

func TestCompactVectorSnapshot(t *testing.T) {
	ctx := t.Context()
	e := newAnchoredStore(t, 0)
	e.SetEmbedder(embedding.Default())
	addSalesNotes(t, e, 1025)
	exec := func(stmt string, args ...any) {
		t.Helper()
		if _, err := e.st.DB.ExecContext(ctx, stmt, args...); err != nil {
			t.Fatal(err)
		}
	}
	const (
		first = "sale-000001"
		tail  = "sale-001025"
		topic = "encrypted websocket authentication"
	)
	exec(`UPDATE memories SET title=?,body=? WHERE id=?`, topic, topic, tail)
	full, err := e.memoryVectors(ctx, KindLearning)
	if err != nil {
		t.Fatal(err)
	}
	// Install a shorter prefix to exercise the production tail and SQLite
	// paths without creating tens of thousands of notes in every test.
	ids := slices.Sorted(maps.Keys(full))
	cached := *e.vectors.Load()
	cached.vectors = nil
	cached.through = ids[len(ids)-2]
	cached.bounds = buildVectorBounds(ids[:len(ids)-1], full)
	e.vectors.Store(&cached)
	q := RecallQuery{TaskHint: topic, Kind: KindLearning}
	lex := []LexResult{{ID: first}, {ID: tail}}
	r := vectorRequest{query: e.emb.Embed(topic), limit: 5, lexical: lex, persist: true}
	want := rankSemantic(r.query, full, r.limit, lex)
	if want.ranked[0] != tail {
		t.Fatal("expected the winner beyond the prefix")
	}
	got, err := e.loadMemoryVectors(ctx, q.Kind, r)
	if err != nil || len(got) >= len(full) || got[first] == nil || got[tail] == nil {
		t.Fatalf("expected filtered prefix with lexical hit and tail, got %d: %v", len(got), err)
	}
	var readers sync.WaitGroup
	for range 4 {
		readers.Go(func() {
			if !reflect.DeepEqual(e.semanticArm(ctx, q, r.limit, lex), want) {
				t.Error("warm ranking changed")
			}
		})
	}
	readers.Wait()
	if all, err := e.memoryVectors(ctx, q.Kind); err != nil || !maps.EqualFunc(full, all, slices.Equal[[]float32]) {
		t.Fatal("unbounded read lost vectors", err)
	}
	// Replacing a model's derived rows does not bump the note revision.
	exec(`UPDATE memory_vectors SET model='different' WHERE memory_id=?`, first)
	if !reflect.DeepEqual(e.semanticArm(ctx, q, r.limit, lex), want) {
		t.Fatal("lost lexical evidence after model replacement")
	}
	if e.vectors.Load() != &cached {
		t.Fatal("unexpected snapshot replacement")
	}
	// A same-millisecond edit must invalidate even an otherwise pruned ID.
	var pruned string
	for _, id := range ids {
		if got[id] == nil {
			pruned = id
			break
		}
	}
	exec(`UPDATE memories SET title=?,body=? WHERE id=?`, topic, topic, pruned)
	exec(`UPDATE memories SET status='archived' WHERE id=?`, tail)
	if hits := e.semanticArm(ctx, q, r.limit, lex); hits == nil || len(hits.ranked) == 0 || hits.ranked[0] != pruned || hits.matches[tail].vector != nil || e.vectors.Load() == &cached {
		t.Fatal("missed edit or returned archived note")
	}
}

func TestVectorSnapshotCapsCompactPrefix(t *testing.T) {
	v := make([]float32, boundDimensions)
	v[0] = 1
	vectors := make(map[string][]float32, maxBoundedVectors+1)
	for i := range maxBoundedVectors + 1 {
		vectors[fmt.Sprintf("%06d", i)] = v
	}
	var s vectorSnapshot
	s.retain(vectors, true)
	if len(s.bounds) != maxBoundedVectors || s.vectors != nil || s.through != fmt.Sprintf("%06d", maxBoundedVectors-1) {
		t.Fatal("incorrect compact prefix")
	}
}
