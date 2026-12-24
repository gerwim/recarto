package graph

import (
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/terms"
)

// Source candidates must have direct word evidence before contextual
// scoring. Similarity cannot corroborate a call or turn a wrapper into
// an implementation.
type sourceRanking struct {
	passages            *passageWindow
	requireConfirmation bool
	lexical, semantic   *conceptRanker
	minimum             int
}

func (r *conceptRanker) sourceRanking(policy sourcePolicy, anchored bool) sourceRanking {
	q := r.query
	q.explain = true // use the same word families in names and bodies
	ranking := sourceRanking{lexical: newConceptRanker(q, nil), minimum: 2, requireConfirmation: policy == confirmedLocations}
	if len(r.pooled) != 0 && (policy == combineRankings || !r.query.explain) {
		ranking.semantic = r
		if !r.query.explain {
			ranking.semantic = newConceptRanker(q, r.model)
		}
	}
	if !anchored || policy == additionalLocation && ranking.semantic == nil {
		ranking.minimum = 3
	}
	return ranking
}

// Keep one copy of the source for both lexical and semantic scoring.
// The checkout reader will reuse its byte slice on the next file.
type bodyMatch struct {
	text      string
	words     topicWords
	frequency wordScores
}

func (r *conceptRanker) matchSource(src []byte) bodyMatch {
	body := bodyMatch{text: string(src)}
	for _, word := range terms.IndexWords(body.text) {
		if len(word) < 2 || len(word) > 64 {
			continue
		}
		word = strings.ToLower(terms.SingularAcronym(word))
		if graphFiller(word) {
			continue
		}
		matches := r.wordCoverage(word)
		body.words |= matches
		if matches != 0 {
			for i := range r.words {
				if matches&(1<<i) != 0 {
					body.frequency[i]++
				}
			}
		}
	}
	return body
}

type sourceMatch struct {
	words  topicWords
	direct bool
}

// A single-statement wrapper needs a match beyond its own name. Without
// scope support, three terms in the body can qualify directly.
func (s sourceRanking) score(h *conceptHit, src []byte, file float64) sourceMatch {
	body := s.lexical.matchSource(src)
	if body.words == 0 {
		return sourceMatch{}
	}
	b := s.lexical.describe(h)
	if h.result.form == parse.BodySimple && body.words&^b.name == 0 {
		return sourceMatch{}
	}
	covered := (body.words | b.scope).count()
	direct := !s.requireConfirmation && covered >= s.minimum && (b.scope != 0 || body.words.count() >= 3)
	// An unanchored question can provisionally keep a pair of words
	// in the same body, subject to independent contextual confirmation.
	if !direct && (s.passages == nil || !s.passages.unanchored || body.words.count() < 2) {
		return sourceMatch{}
	}
	h.behavior = b
	if direct && h.result.form == parse.BodySimple {
		b.expression = body.words &^ b.scope
	}
	if s.semantic != nil {
		h.result.Score = s.semantic.implementationScore(h, body, file)
		return sourceMatch{body.words, direct}
	}
	// A supporting location for a well documented answer and searches
	// with embeddings disabled rely entirely on direct word coverage.
	score := float64(covered) + .45*float64(body.words.count()) + .4*float64(b.name.count())
	if h.result.form == parse.BodyCompound {
		score *= 1.25
	}
	h.result.Score = score
	return sourceMatch{body.words, direct}
}

func (r *conceptRanker) implementationScore(h *conceptHit, body bodyMatch, fileScore float64) float64 {
	var coverage wordScores
	add := func(words []string, weight float64) {
		for _, word := range words {
			if graphFiller(word) {
				continue
			}
			sims := r.word(word)
			for i := range r.words {
				coverage[i] = max(coverage[i], weight*sims[i])
			}
		}
	}
	owner := ""
	if i := lastDot(h.result.QualifiedName); i >= 0 {
		owner = h.result.QualifiedName[:i]
	}
	add(r.fields.search(h.result.Name, 24), 1)
	add(r.fields.search(owner, 24), .75)
	add(strings.Fields(h.location), .5)
	title := strings.Join(r.fields.search(h.result.Name+" "+owner+" "+h.location, 16), " ")
	words := r.fields.search(body.text, 256)
	add(words, .75)
	var score float64
	for i := range r.words {
		// A recurring term can distinguish a central operation from one
		// incidental mention. Cap its contribution below a new term.
		f := body.frequency[i]
		score += coverage[i] + .25*f/(1+f)
	}
	score /= float64(len(r.words))

	// A short description preserves the role of the operation. Expand it
	// with its first few identifiers to disambiguate generic names.
	prefix := strings.Join(words[:min(32, len(words))], " ")
	lead := strings.Join(r.fields.search(title+" "+prefix, 48), " ")
	score += .5 * similarity(r.pooled, r.buffer.Embed(r.model, title))
	score += .5 * similarity(r.pooled, r.buffer.Embed(r.model, lead))
	// Give substantive bodies a small preference over thin wrappers,
	// with diminishing returns as the implementation grows.
	size := float64(len(body.text))
	score += .1*fileScore + .2*size/(size+128)
	if h.result.form == parse.BodyCompound {
		score += .05
	}
	return score
}
