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
	query       conceptQuery
	model       *embedding.Model
	words       []queryWord
	pooled      []float32
	wordsPrompt string
	wordsVec    []float32
	scores      map[string]wordScores
	lexical     map[string]topicWords
	prefixes    sourcePrefixes
	phrases     terms.Phrases
	buffer      embedding.Buffer
	fields      wordBuffer
}

type wordScores [maxConceptTerms]float64

func newConceptRanker(q conceptQuery, model *embedding.Model) *conceptRanker {
	r := &conceptRanker{query: q, model: model}
	if model == nil {
		r.lexical = make(map[string]topicWords)
	} else {
		r.scores = make(map[string]wordScores)
	}
	for _, word := range q.words {
		aliases := codeAliases(word)
		r.words = append(r.words, queryWord{word, aliases, model.Embed(word)})
		if model == nil {
			r.prefixes.add(word)
			for _, alias := range aliases {
				r.prefixes.add(alias)
			}
		}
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

type queryWord struct {
	text    string
	aliases []string
	vector  []float32
}

// Literal words and abbreviations outrank derived forms. The local
// model can still supply stronger evidence for a particular spelling.
func (q queryWord) match(word string, vector []float32, explain bool) float64 {
	switch {
	case q.text == word:
		return 1
	case slices.Contains(q.aliases, word):
		return .95
	}
	score := similarity(vector, q.vector)
	if sameInflection(q.text, word) {
		return max(score, .85)
	}
	for _, alias := range q.aliases {
		if sameInflection(alias, word) {
			return max(score, .75)
		}
	}
	if explain && score < .75 && relatedWord(q.text, word) {
		return .75
	}
	return score
}

func (r *conceptRanker) word(word string) wordScores {
	if s, ok := r.scores[word]; ok {
		return s
	}
	var out wordScores
	v := r.buffer.Embed(r.model, word)
	for i, term := range r.words {
		out[i] = term.match(word, v, r.query.explain)
	}
	// A joined spelling covers both parts of the query.
	for i := 1; i < len(r.words); i++ {
		left, right := r.words[i-1].text, r.words[i].text
		if len(word) == len(left)+len(right) && word == left+right {
			out[i-1] = max(out[i-1], .95)
			out[i] = max(out[i], .95)
		}
	}
	if r.scores != nil {
		r.scores[word] = out
	}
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
	return r.scoreFields(h, h.result.Score/best)
}

// A candidate found outside full-text search has no BM25 contribution.
// Its projection similarity is a recall signal only.
func (r *conceptRanker) scoreFields(h *conceptHit, lexical float64) conceptRank {
	var scores wordScores
	var text strings.Builder
	add := func(words []string, weight float64) {
		for _, w := range words {
			if graphFiller(w) {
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
	name := searchWords(h.result.Name, 24)
	add(name, 1)
	title := similarity(r.pooled, r.buffer.Embed(r.model, text.String()))
	if i := lastDot(h.result.QualifiedName); i >= 0 {
		add(searchWords(h.result.QualifiedName[:i], 24), .75)
	}
	add(strings.Fields(r.declaration(h, name)), .7)
	add(strings.Fields(h.location), .75)
	add(strings.Fields(h.documentation), .82)
	if h.behavior != nil {
		add(h.behavior.called, .75)
	}
	pooled := similarity(r.pooled, r.buffer.Embed(r.model, text.String()))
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
	score := .4*lexical + coverage + .4*(balance+title+pooled)
	score *= r.query.intent.kindWeight(h.result.Kind)
	if h.behavior != nil {
		score = h.behavior.boost(score)
	}
	return conceptRank{score, r.evidence(strong, coverage, pooled)}
}

// Allow partial matches for short keyword searches. A longer question
// needs support for at least two distinct ideas. With no model, require
// broad lexical coverage or three matching terms. With a model, token
// evidence and whole-document similarity can corroborate a weaker hit.
func (r *conceptRanker) evidence(strong int, coverage, pooled float64) matchEvidence {
	if !r.query.question || len(r.words) < 3 {
		return strongMatch
	}
	if strong < 2 {
		return irrelevant
	}
	if len(r.pooled) == 0 {
		if strong >= 3 || coverage >= .45 {
			return strongMatch
		}
	} else if coverage >= .45 && (strong >= 3 || coverage+pooled >= .95) {
		return strongMatch
	}
	return partialMatch
}

// declarationTerms ends at the first assignment to avoid indexing
// initializer values. A function supplied by assignment can still have
// a parameter list there. Recover it only to corroborate a requested
// operation already in the candidate set. An incidental parameter like
// "user" must not put every handler on a page about user registration.
func (r *conceptRanker) declaration(h *conceptHit, name []string) string {
	s := h.result
	if !isOperationKind(s.Kind) || len(r.words) < 3 || !r.query.openQuestion() {
		return h.declaration
	}
	i := strings.IndexAny(s.Signature, "(={\"'`")
	if i < 0 || s.Signature[i] != '=' {
		return h.declaration
	}
	if _, full := r.coverage(name); !full {
		return h.declaration
	}
	// As for other declarations, stop at a default, literal or body.
	tail := strings.TrimSpace(s.Signature[i+1:])
	tail = strings.TrimSpace(strings.TrimPrefix(tail, "async"))
	tail = strings.TrimSpace(strings.TrimPrefix(tail, "function"))
	if !strings.HasPrefix(tail, "(") {
		return h.declaration
	}
	if end := strings.IndexByte(tail, ')'); end >= 0 {
		tail = tail[:end+1]
	}
	return declarationTerms(s.Signature[:i] + tail)
}
