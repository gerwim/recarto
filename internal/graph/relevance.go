package graph

import (
	"math"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/terms"
)

// Each query owns its cache. A term recurring across many signatures is
// compared to the query only once. No repository vocabulary or prompt text
// is retained between calls.
type conceptRanker struct {
	query  conceptQuery
	model  *embedding.Model
	words  [][]float32
	pooled []float32
	cache  map[string]wordScores
}

type wordScores [maxConceptTerms]float64

func newConceptRanker(q conceptQuery, model *embedding.Model) *conceptRanker {
	r := &conceptRanker{query: q, model: model, cache: make(map[string]wordScores)}
	for _, word := range q.words {
		r.words = append(r.words, model.Embed(word))
	}
	r.pooled = model.Embed(strings.Join(q.words, " "))
	return r
}

// The local model returns unit-length vectors. A disabled model or an
// out-of-vocabulary word contributes no semantic evidence.
func similarity(a, b []float32) float64 {
	if len(a) != len(b) {
		return 0
	}
	var dot float32
	for i, v := range a {
		dot += v * b[i]
	}
	return max(0, float64(dot))
}

func (r *conceptRanker) word(word string) wordScores {
	if s, ok := r.cache[word]; ok {
		return s
	}
	var out wordScores
	v := r.model.Embed(word)
	for i, term := range r.query.words {
		switch {
		case word == term:
			out[i] = 1
		case slices.Contains(graphSynonyms[term], word):
			out[i] = .95
		default:
			out[i] = similarity(v, r.words[i])
		}
	}
	r.cache[word] = out
	return out
}

type matchEvidence uint8

const (
	irrelevant matchEvidence = iota
	partialMatch
	strongMatch
)

type conceptRank struct {
	score    float64
	evidence matchEvidence
}

// Prefer a candidate covering several ideas over a high BM25 score on
// just one rare word. Each query word receives its best evidence across
// the fields, so repeated occurrences cannot inflate coverage.
func (r *conceptRanker) score(h *conceptHit, best float64) conceptRank {
	var scores wordScores
	var text strings.Builder
	add := func(words []string, weight float64) {
		for _, w := range words {
			if terms.IsPromptWord(w) {
				continue
			}
			text.WriteString(w)
			text.WriteByte(' ')
			s := r.word(w)
			for i := range r.query.words {
				scores[i] = max(scores[i], s[i]*weight)
			}
		}
	}
	add(searchWords(h.result.Name, 24), 1)
	title := similarity(r.pooled, r.model.Embed(text.String()))
	if i := lastDot(h.result.QualifiedName); i >= 0 {
		add(searchWords(h.result.QualifiedName[:i], 24), .75)
	}
	add(strings.Fields(h.declaration), .7)
	add(strings.Fields(h.location), .75)
	add(strings.Fields(h.documentation), .82)
	pooled := similarity(r.pooled, r.model.Embed(text.String()))
	strong := 0
	var coverage float64
	product := 1.0
	for _, s := range scores[:len(r.query.words)] {
		coverage += s
		product *= max(s, .06)
		if s >= .60 {
			strong++
		}
	}
	n := float64(len(r.query.words))
	coverage /= n
	// The geometric mean rewards matches spanning the whole request
	// while a small floor tolerates a single unknown word.
	balance := math.Pow(product, 1/n)
	lexical := h.result.Score / best
	score := .4*lexical + coverage + .4*(balance+title+pooled)
	if h.result.Kind != "function" && h.result.Kind != "method" && h.result.Kind != "constructor" {
		score *= .75
	}
	return conceptRank{score, r.evidence(strong, coverage, pooled)}
}

// Short keyword searches intentionally allow partial matches. For longer
// questions require several specific terms or agreement between token
// coverage and the meaning of the whole declaration. When the local model
// is disabled, only literal and abbreviation matches contribute.
func (r *conceptRanker) evidence(strong int, coverage, pooled float64) matchEvidence {
	if !r.query.question || len(r.query.words) < 3 || strong >= 3 {
		return strongMatch
	}
	if strong >= 2 {
		if len(r.pooled) == 0 || coverage+pooled >= .95 {
			return strongMatch
		}
		return partialMatch
	}
	if coverage >= .40 && pooled >= .40 && coverage+pooled >= .95 {
		return strongMatch
	}
	return irrelevant
}
