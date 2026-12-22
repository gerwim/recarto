package memory

import (
	"cmp"
	"container/heap"
	"context"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
)

// Embedder turns text into an L2-normalized vector. ID identifies the vector
// space, so changing models lazily invalidates persisted vectors.
type Embedder interface {
	ID() string
	Embed(text string) []float32
}

// SetEmbedder installs the semantic backend; nil disables semantic recall.
func (e *Engine) SetEmbedder(emb Embedder) {
	e.emb = emb
	e.vectors.Store(nil)
}

// SemanticEnabled reports whether local semantic embeddings are active on e.
func (e *Engine) SemanticEnabled() bool { return e.emb != nil }

type semanticHits struct {
	ranked []string
	cos    map[string]float64
}

func (e *Engine) semanticArm(ctx context.Context, q RecallQuery, n int, lex []LexResult) *semanticHits {
	if e.emb == nil || q.LexicalOnly || strings.TrimSpace(q.TaskHint) == "" {
		return nil
	}
	qv := e.emb.Embed(strings.TrimSpace(q.TaskHint))
	if qv == nil {
		return nil
	}
	vecs, err := e.memoryVectors(ctx, q.Kind)
	if err != nil {
		return nil
	}
	return rankSemantic(qv, vecs, n, lex)
}

type vectorMatch struct {
	id    string
	score float64
}

func compareVectorMatch(a, b vectorMatch) int {
	if a.score != b.score {
		return cmp.Compare(b.score, a.score)
	}
	return cmp.Compare(a.id, b.id)
}

// The root holds the least relevant retained result, including the
// deterministic ID tie-break. Only the best k need a final sort.
type vectorHeap []vectorMatch

func (h vectorHeap) Len() int           { return len(h) }
func (h vectorHeap) Less(i, j int) bool { return compareVectorMatch(h[i], h[j]) > 0 }
func (h vectorHeap) Swap(i, j int)      { h[i], h[j] = h[j], h[i] }
func (h *vectorHeap) Push(x any)        { *h = append(*h, x.(vectorMatch)) }
func (h *vectorHeap) Pop() any {
	i := len(*h) - 1
	v := (*h)[i]
	*h = (*h)[:i]
	return v
}

func rankSemantic(query []float32, vectors map[string][]float32, limit int, lex []LexResult) *semanticHits {
	k := min(limit, len(vectors))
	if limit < 0 {
		k = len(vectors)
	}
	best := make(vectorHeap, 0, k)
	for id, v := range vectors {
		if k == 0 || len(v) != len(query) {
			continue
		}
		hit := vectorMatch{id, dotProduct(query, v)}
		if len(best) < k {
			best = append(best, hit)
			if len(best) == k && k < len(vectors) {
				heap.Init(&best)
			}
		} else if compareVectorMatch(hit, best[0]) < 0 {
			best[0] = hit
			heap.Fix(&best, 0)
		}
	}
	slices.SortFunc(best, compareVectorMatch)
	hits := &semanticHits{ranked: make([]string, len(best)), cos: make(map[string]float64, len(best)+len(lex))}
	for i, hit := range best {
		hits.ranked[i] = hit.id
		hits.cos[hit.id] = hit.score
	}
	// The relevance floor also tests lexical candidates outside the
	// semantic shortlist. Retain their scores without ranking them twice.
	for _, match := range lex {
		if _, ok := hits.cos[match.ID]; !ok {
			if v := vectors[match.ID]; len(v) == len(query) {
				hits.cos[match.ID] = dotProduct(query, v)
			}
		}
	}
	return hits
}

func dotProduct(a, b []float32) float64 {
	var dot float64
	for i, x := range a {
		dot += float64(x) * float64(b[i])
	}
	return dot
}

var _ Embedder = (*embedding.Model)(nil)
