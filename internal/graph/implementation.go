package graph

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/terms"
)

// Source candidates must have direct word evidence before contextual
// scoring. Similarity cannot corroborate a call or turn a wrapper into
// an implementation.
type sourceRanking struct {
	passages            *passageWindow
	mapping             *regexp.Regexp
	requireConfirmation bool
	lexical, semantic   *conceptRanker
	minimum             int
}

var fromTo = regexp.MustCompile(`(?i)\bfrom\s+([[:alnum:]_]{2,64})\s+to\s+([[:alnum:]_]{2,64})\b`)

// A pair of adjacent arguments or a map entry can distinguish a
// requested transition from its inverse. Restrict this signal to two
// explicit query terms in order on one line of a verified body.
func (q conceptQuery) mapping() *regexp.Regexp {
	if !q.openQuestion() {
		return nil
	}
	m := fromTo.FindStringSubmatch(q.text)
	if m == nil || strings.EqualFold(m[1], m[2]) ||
		!slices.Contains(q.words, strings.ToLower(m[1])) || !slices.Contains(q.words, strings.ToLower(m[2])) {
		return nil
	}
	return regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(m[1]) + `[ \t]*(?:,|:|=>|->)[ \t]*` + regexp.QuoteMeta(m[2]) + `\b`)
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
	ranking.mapping = q.mapping()
	if q.openQuestion() {
		ranking.lexical.phrases = terms.QuestionPhrases(q.text, q.words)
	}
	return ranking
}

// Keep one copy of the source for both lexical and semantic scoring.
// The checkout reader will reuse its byte slice on the next file.
type bodyMatch struct {
	text      string
	words     topicWords
	frequency wordScores
	phrase    bool
}

// Lexical inflections, related words and joined names all retain the
// first two bytes of a query term or alias. Keep five bits per ASCII
// byte so case variants share a bucket. Collisions only do extra work.
type sourcePrefixes [32]uint32

func (p *sourcePrefixes) add(term string) {
	if len(term) == 0 {
		return
	}
	first := term[0] & 31
	if len(term) == 1 {
		// In a joined spelling the next byte belongs to the next word.
		p[first] = ^uint32(0)
	} else {
		p[first] |= 1 << (term[1] & 31)
	}
}

// Called only for words of at least two bytes. A non-ASCII prefix
// needs the full Unicode case conversion before comparison.
func (p *sourcePrefixes) possible(word string) bool {
	return word[0] >= utf8.RuneSelf || word[1] >= utf8.RuneSelf ||
		p[word[0]&31]&(1<<(word[1]&31)) != 0
}

func (r *conceptRanker) matchSource(src []byte) bodyMatch {
	body := bodyMatch{text: string(src)}
	for pos, raw := range terms.IndexWords(body.text) {
		if len(raw) < 2 || len(raw) > 64 {
			continue
		}
		if r.lexical != nil && !r.prefixes.possible(raw) {
			continue
		}
		word := strings.ToLower(terms.SingularAcronym(raw))
		if graphFiller(word) {
			continue
		}
		matches := r.wordCoverage(word)
		body.words |= matches
		if matches != 0 {
			if !body.phrase && len(r.phrases) != 0 {
				body.phrase = r.phrases.At(body.text, pos, raw)
			}
			for i := range r.words {
				if matches&(1<<i) != 0 {
					body.frequency[i]++
				}
			}
		}
	}
	for i, w := range r.words {
		if body.words&(1<<i) == 0 && MatchesSyntaxLiteral(w.text, body.text) {
			body.words |= 1 << i
			body.frequency[i] = 1
		}
	}
	return body
}

// MatchesSyntaxLiteral bridges English character names in a query to quoted
// character or string syntax literals in source code (e.g. "backslash" ->
// `'\\'` or `"\\"`, "leading zero" -> `'0'`, "dashes" -> `'-'`), without
// matching ordinary language operators, comments, or numeric loop bounds.
func MatchesSyntaxLiteral(term, src string) bool {
	switch term {
	case "backslash", "backslashes":
		return strings.Contains(src, `\\`) || strings.Contains(src, `'\'`)
	case "slash", "slashes":
		return strings.Contains(src, `'/'`) || strings.Contains(src, `"/"`) || strings.Contains(src, `"//"`)
	case "dash", "dashes", "hyphen", "hyphens":
		return strings.Contains(src, `'-'`) || strings.Contains(src, `"-"`)
	case "underscore", "underscores":
		return strings.Contains(src, `'_'`) || strings.Contains(src, `"_"`)
	case "percent":
		return strings.Contains(src, `'%'`) || strings.Contains(src, `"%"`)
	case "newline", "newlines":
		return strings.Contains(src, `'\n'`) || strings.Contains(src, `"\n"`) || strings.Contains(src, `'\r'`) || strings.Contains(src, `"\r"`)
	case "zero", "zeros", "zeroes":
		return strings.Contains(src, `'0'`) || strings.Contains(src, `"0"`)
	case "dot", "dots", "period", "periods":
		return strings.Contains(src, `'.'`) || strings.Contains(src, `"."`)
	case "colon", "colons":
		return strings.Contains(src, `':'`) || strings.Contains(src, `":"`)
	case "hash", "hashes":
		return strings.Contains(src, `'#'`) || strings.Contains(src, `"#"`)
	case "plus":
		return strings.Contains(src, `'+'`) || strings.Contains(src, `"+"`)
	}
	return false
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
	// across the body and enclosing scope, subject to independent
	// contextual confirmation.
	if !direct && (s.passages == nil || !s.passages.unanchored || covered < 2) {
		return sourceMatch{}
	}
	h.behavior = b
	if direct && h.result.form == parse.BodySimple {
		b.expression = body.words &^ b.scope
	}
	if s.semantic != nil {
		h.result.Score = s.semantic.implementationScore(h, body, file)
	} else {
		// A supporting location for a well documented answer and searches
		// with embeddings disabled rely entirely on direct word coverage.
		score := float64(covered) + .45*float64(body.words.count()) + .4*float64(b.name.count())
		if h.result.form == parse.BodyCompound {
			score *= 1.25
		}
		h.result.Score = score
	}
	// A diagnostic repeating a whole phrase from the question can
	// distinguish an implementation from callers with the same terms.
	if direct && body.phrase {
		h.result.Score += .32
	} else if direct && s.mapping != nil && s.mapping.MatchString(body.text) {
		h.result.Score += .2
	}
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
