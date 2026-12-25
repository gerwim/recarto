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

// Keep a reference to each shortlisted vector so that a borderline
// result can be checked without reloading the note or the full snapshot.
type semanticEvidence struct {
	cosine float64
	vector []float32
}

type semanticHits struct {
	ranked  []string
	matches map[string]semanticEvidence
}

func (e *Engine) semanticArm(ctx context.Context, q RecallQuery, n int, lex []LexResult) *semanticHits {
	if e.emb == nil || q.LexicalOnly || strings.TrimSpace(q.TaskHint) == "" {
		return nil
	}
	qv := e.emb.Embed(strings.TrimSpace(q.TaskHint))
	if qv == nil {
		return nil
	}
	vecs, err := e.loadMemoryVectors(ctx, q.Kind, vectorRequest{
		persist: true, query: qv, limit: n, lexical: lex,
	})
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

// Keep the best k matches. Screening uses the same heap with conservative
// lower bounds, then the final ranking uses the original dot products.
func (h *vectorHeap) offer(hit vectorMatch, k int) {
	if len(*h) < k {
		*h = append(*h, hit)
		if len(*h) == k {
			heap.Init(h)
		}
	} else if compareVectorMatch(hit, (*h)[0]) < 0 {
		(*h)[0] = hit
		heap.Fix(h, 0)
	}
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
		best.offer(vectorMatch{id, dotProduct(query, v)}, k)
	}
	slices.SortFunc(best, compareVectorMatch)
	hits := &semanticHits{
		ranked:  make([]string, len(best)),
		matches: make(map[string]semanticEvidence, len(best)+len(lex)),
	}
	for i, hit := range best {
		hits.ranked[i] = hit.id
		hits.matches[hit.id] = semanticEvidence{cosine: hit.score, vector: vectors[hit.id]}
	}
	// The relevance floor also tests lexical candidates outside the
	// semantic shortlist. Retain their scores without ranking them twice.
	for _, match := range lex {
		if _, ok := hits.matches[match.ID]; !ok {
			if v := vectors[match.ID]; len(v) == len(query) {
				hits.matches[match.ID] = semanticEvidence{cosine: dotProduct(query, v), vector: v}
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
