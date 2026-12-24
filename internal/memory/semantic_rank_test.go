package memory

import (
	"cmp"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strconv"
	"testing"
)

// Use many ties so a top-k implementation must account for IDs even at
// the cutoff, and include a lexical candidate outside the semantic top k.
func TestSemanticRankingMatchesFullSort(t *testing.T) {
	query := []float32{1, 0}
	vectors := map[string][]float32{"empty": nil, "other-model": {1}}
	var ids []string
	for i := range 430 {
		id := strconv.Itoa(i)
		vectors[id] = []float32{float32(i%11)/5 - 1, 0}
		ids = append(ids, id)
	}
	slices.SortFunc(ids, func(a, b string) int {
		return cmp.Or(cmp.Compare(vectors[b][0], vectors[a][0]), cmp.Compare(a, b))
	})
	for _, limit := range []int{0, 1, 7, 50, 201, 420, 430, math.MaxInt} {
		hits := rankSemantic(query, vectors, limit, []LexResult{{ID: "0"}})
		if !slices.Equal(hits.ranked, ids[:min(limit, len(ids))]) {
			t.Errorf("wrong semantic order or size for limit %d", limit)
		}
		for _, id := range append(slices.Clone(hits.ranked), "0") {
			if match, ok := hits.matches[id]; !ok || match.cosine != float64(vectors[id][0]) || !slices.Equal(match.vector, vectors[id]) {
				t.Fatalf("limit %d: missing or incorrect similarity for %s", limit, id)
			}
		}
	}
}

func BenchmarkSemanticRanking(b *testing.B) {
	for _, size := range []int{73, 1000, 10000} {
		b.Run(fmt.Sprintf("memories-%d", size), func(b *testing.B) {
			rng := rand.New(rand.NewPCG(13, 42))
			vector := func() []float32 {
				v := make([]float32, 256)
				for i := range v {
					v[i] = rng.Float32() - .5
				}
				return v
			}
			query := vector()
			vectors := make(map[string][]float32, size)
			var lexical []LexResult
			for i := range size {
				id := strconv.Itoa(i)
				vectors[id] = vector()
				if i < 50 {
					lexical = append(lexical, LexResult{ID: id})
				}
			}
			for b.Loop() {
				if got := rankSemantic(query, vectors, 50, lexical); len(got.ranked) != 50 {
					b.Fatal(len(got.ranked))
				}
			}
		})
	}
}
