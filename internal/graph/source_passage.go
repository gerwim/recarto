package graph

import (
	"context"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding/minilm"
	"github.com/gerwim/recarto/internal/terms"
)

// A source window is local to one search. Limit contextual encoding
// to two short descriptions for each of the best verified operations.
const maxPassages = 24

type passageWindow struct {
	model        *minilm.Model
	descriptions *descriptionCache
	lexical      map[string]bool
	eligible     map[string]bool
	unanchored   bool
	top          []passage
}

type passage struct {
	hit   conceptHit
	body  string
	prior float64
	match sourceMatch
}

func (w *passageWindow) consider(h conceptHit, file []byte, fileScore float64, match sourceMatch) {
	// Break close ties using the ranking of the enclosing file, then
	// preserve scan order. Only retain bytes for contenders.
	prior := h.result.Score + .25*fileScore
	pos := len(w.top)
	for pos > 0 && prior > w.top[pos-1].prior {
		pos--
	}
	if pos == maxPassages {
		return
	}
	if len(w.top) == maxPassages {
		w.top = w.top[:maxPassages-1]
	}
	h.documentation = documentationWords(precedingComment(file[:h.start], h.result.Language))
	// evidenceReader reuses its buffer on every file. The string owns
	// a copy so this operation cannot be scored against another file.
	body := string(file[h.start:h.end])
	w.top = slices.Insert(w.top, pos, passage{hit: h, body: body, prior: prior, match: match})
}

// Prefer an independently strong implementation over a new interpretation
// of one short passage. Recheck only when the leading result needs help.
func (w *passageWindow) strongLead() bool {
	var lead *passage
	for i := range w.top {
		p := &w.top[i]
		if p.match.direct && (lead == nil || p.hit.result.Score > lead.hit.result.Score) {
			lead = p
		}
	}
	return lead != nil && lead.match.words.count() >= 3 && lead.hit.behavior.scope != 0 && lead.hit.result.Score >= 1.5
}

func (w *passageWindow) rank(ctx context.Context, r *conceptRanker, direct []conceptHit) ([]conceptHit, error) {
	if len(w.top) == 0 || w.strongLead() {
		return direct, nil
	}
	traceSearch(ctx, "compared", w.top)
	query := r.centroid()
	if r.wordsPrompt == "" {
		r.wordsPrompt = strings.Join(r.query.words, " ")
	}
	batch := make([]rankingText, 1, 1+2*len(w.top))
	batch[0] = rankingText{text: r.wordsPrompt, vector: r.wordsVec}
	for i := range w.top {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := &w.top[i]
		name := strings.Join(searchWords(p.hit.result.QualifiedName, 16), " ")
		segment := r.bestSegment(query, p.body)
		batch = append(batch,
			rankingText{text: passageText(name, p.hit.documentation), declaration: true},
			rankingText{text: passageText(name, segment)})
	}
	// The name and its preceding comment are query-independent. Body
	// segments and the prompt are never cached beyond this request.
	vec := w.descriptions.encodeBatch(ctx, w.model, batch)
	if r.wordsVec == nil {
		r.wordsVec = vec[0]
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w.selectHits(vec, direct), nil
}

func passageText(name, content string) string {
	return strings.Join(searchWords(name+" "+content, 24), " ")
}

func (w *passageWindow) selectHits(vec [][]float32, direct []conceptHit) []conceptHit {
	var best float64
	var broad bool
	var confirmed, additional []conceptHit
	for i, p := range w.top {
		// A comment and an implementation can express the same thing.
		// Take the stronger of the two, never two votes.
		doc := similarity(vec[0], vec[1+2*i])
		op := similarity(vec[0], vec[2+2*i])
		score := max(doc, op)
		best = max(best, score)
		// Three independently matched terms in a single implementation
		// can corroborate an otherwise borderline contextual match.
		// Agreement with the declaration search provides an independent
		// anchor for paraphrased symptom descriptions.
		inLexical := w.lexical[p.hit.result.NodeID]
		inEligible := w.eligible[p.hit.result.NodeID]
		if p.match.words.count() >= 3 && score >= .42 ||
			inEligible && p.match.words.count() >= 3 && score >= .27 ||
			inLexical && p.match.words.count() >= 2 && score >= .39 {
			broad = true
		}
		h := p.hit
		h.result.Score = .65*p.prior + score
		if p.match.direct {
			confirmed = append(confirmed, h)
		} else if score >= .30 || inEligible && p.match.words.count() >= 3 && score >= .27 {
			additional = append(additional, h)
		}
	}
	// A weak encoder result cannot overrule an existing ranking, or
	// admit a group made up entirely of partial matches.
	if !w.unanchored && best < .55 || len(confirmed) == 0 && best < .50 && !broad {
		return direct
	}
	return append(confirmed, additional...)
}

// Use the inexpensive word model to find a relevant view of a long
// body. Half-overlapping windows avoid cutting an operation at a fixed
// boundary. The prefix cap also bounds work on generated or dense code.
func (r *conceptRanker) bestSegment(query []float32, body string) string {
	const width = 20
	var words []string
	for _, word := range terms.IndexWords(body) {
		if len(word) < 2 || len(word) > 64 {
			continue
		}
		word = strings.ToLower(terms.SingularAcronym(word))
		if graphFiller(word) {
			continue
		}
		words = append(words, word)
		if len(words) == 1536 {
			break
		}
	}
	return r.buffer.BestHalfWindow(r.model, words, width/2, query)
}
