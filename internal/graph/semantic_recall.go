package graph

import (
	"context"
	"math"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding/minilm"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// Search the whole worktree only for weakly anchored questions. Direct
// navigation, a coordinating function, a well-documented answer or a
// full group of similar APIs can finish using the cheaper retrieval paths.
func (q conceptQuery) needsSemanticCandidates(ranked []*conceptHit, policy sourcePolicy) bool {
	if len(productionHits(ranked)) == 0 {
		return true
	}
	if q.explain && policy != combineRankings {
		return false
	}
	if !q.explain && leadingDeclarations(ranked) >= questionPage {
		return false
	}
	lead := ranked[0]
	b := lead.behavior
	if b == nil {
		b = newConceptRanker(q, nil).describe(lead)
	}
	// A phrase in the name, or a name and surrounding scope covering
	// at least half the request (up to three terms), is a usable anchor.
	return b.name.count() < 2 && (b.name == 0 || b.scope.count() < min(3, (len(q.words)+1)/2))
}

// Pool normalized word vectors so a term split across several subword
// tokens cannot dominate the rest of a question.
func (r *conceptRanker) centroid() []float32 {
	if len(r.pooled) == 0 {
		return nil
	}
	sum := make([]float32, len(r.pooled))
	for _, word := range r.words {
		for i, x := range word.vector {
			sum[i] += x
		}
	}
	var norm float64
	for _, x := range sum {
		norm += float64(x * x)
	}
	if norm == 0 {
		return nil
	}
	scale := float32(1 / math.Sqrt(norm))
	for i := range sum {
		sum[i] *= scale
	}
	return sum
}

type semanticRecall struct {
	candidates []conceptHit // bounded raw window for same-file comparisons
	selected   []conceptHit // independently confirmed results
}

// The compact scan only proposes candidates. A second, contextual
// encoder checks their descriptions against the same focused terms.
// Release the SQLite read snapshot before running the encoder.
func (e *Engine) semanticHits(ctx context.Context, wt, lang string, r *conceptRanker, anchored bool, lexicalSet map[string]bool) (semanticRecall, error) {
	model := minilm.Default()
	if model == nil {
		return semanticRecall{}, nil
	}
	pool := semanticPool{projection: r.model.Project(r.centroid()), limit: conceptWindow, minimum: .30}
	if pool.projection == nil {
		return semanticRecall{}, nil
	}
	var hits []conceptHit
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		var err error
		hits, err = pool.find(ctx, c, wt, lang)
		return err
	})
	if err != nil {
		return semanticRecall{}, err
	}
	top := r.semanticShortlist(hits)
	traceSearch(ctx, "semantic", hits)
	traceSearch(ctx, "shortlist", top)
	if len(top) == 0 {
		return semanticRecall{}, nil
	}
	query, docs := r.encodeWords(ctx, &e.descriptions, model, top, semanticDescription)
	if err := ctx.Err(); err != nil {
		return semanticRecall{}, err
	}
	return semanticRecall{candidates: hits, selected: r.selectSemantic(top, query, docs, anchored, lexicalSet)}, nil
}

const (
	companionSimilarity = .40
	semanticWindow      = 32
	semanticSlots       = questionPage - 2
)

// Reserve the contextual encoder for a fixed number of descriptions.
// A repetitive API can dominate the raw vector neighbors. Let a strong
// field match from deeper in the index window compete for those slots,
// even when no individual spelling put it in the full-text shortlist.
func (r *conceptRanker) semanticShortlist(hits []conceptHit) []*conceptHit {
	hideStubs := r.query.implementationQuestion() && slices.ContainsFunc(hits, func(h conceptHit) bool {
		return r.query.intent.priority(h.result) == 0 && !typeDeclarationStub(h.result)
	})
	top := make([]*conceptHit, 0, len(hits))
	for i := range hits {
		if r.query.intent.priority(hits[i].result) == 0 && (!hideStubs || !typeDeclarationStub(hits[i].result)) {
			top = append(top, &hits[i])
		}
	}
	if len(top) <= semanticWindow {
		return top
	}
	eligible := top[:0]
	for i, h := range top {
		fields := r.scoreFields(h, 0)
		if i >= semanticWindow && fields.evidence != strongMatch {
			continue
		}
		h.result.Score += fields.score
		eligible = append(eligible, h)
	}
	slices.SortStableFunc(eligible, compareConcepts)
	return eligible[:semanticWindow]
}

func semanticDescription(h *conceptHit) string {
	text := semanticText(h.result.Name, h.result.QualifiedName, h.location, h.documentation)
	return strings.Join(searchWords(text, 16), " ")
}

func (r *conceptRanker) selectSemantic(hits []*conceptHit, query []float32, docs [][]float32, anchored bool, lexicalSet map[string]bool) []conceptHit {
	lexical := newConceptRanker(r.query, nil)
	var selected []conceptHit
	// Allow a little more latitude for companions of a confirmed
	// semantic answer than for displacing a grounded search result.
	minimum := companionSimilarity
	if anchored {
		minimum = .42
	}
	supported := anchored
	for i, h := range hits {
		sim := similarity(query, docs[i])
		if sim < minimum {
			continue
		}
		b := lexical.describe(h)
		// With no independent match, a similar name alone is too weak.
		// Require a high-confidence description and a term outside the
		// name in the owner, path or documentation to admit the group,
		// or independent lexical-window agreement, or a strong documented
		// description that does not merely echo a matching name.
		outside := (b.scope | b.doc) &^ b.name
		hasBody := h.result.form != parse.BodyUnknown
		if sim >= .5 && outside != 0 ||
			hasBody && lexicalSet[h.result.NodeID] && outside != 0 && sim >= .41 ||
			hasBody && sim >= .54 && h.documentation != "" && b.name == 0 {
			supported = true
		}
		h.result.Score = r.scoreFields(h, 0).score + sim
		if r.query.explain {
			h.behavior = b
		}
		selected = append(selected, *h)
	}
	if !supported {
		return nil
	}
	slices.SortStableFunc(selected, func(a, b conceptHit) int { return compareConcepts(&a, &b) })
	return selected
}

// A contract and its same-named implementation can belong to distinct
// owners. Preserve both locations without using a third semantic match
// to crowd out a different operation on the first page.
func repeatsImplementation(candidate SearchResult, shown []*conceptHit) bool {
	if candidate.form != parse.BodyUnknown || candidate.fileHash == "" || !isOperationKind(candidate.Kind) {
		return false
	}
	for _, lead := range shown {
		r := lead.result
		if r.form != parse.BodyUnknown && r.Kind == candidate.Kind && r.Name == candidate.Name &&
			r.Path == candidate.Path && r.fileHash == candidate.fileHash {
			return true
		}
	}
	return false
}

// Leave the first two independently grounded locations intact. Semantic
// matches can fill up to three remaining places on the first task page.
func addSemantic(ranked []*conceptHit, extra []conceptHit) []*conceptHit {
	if len(extra) == 0 {
		return ranked
	}
	pos := min(2, len(productionHits(ranked)))
	for i := range min(semanticSlots, len(extra)) {
		at := pos
		if repeatsImplementation(extra[i].result, ranked[:pos]) {
			at = min(questionPage, len(productionHits(ranked)))
		}
		var added bool
		ranked, added = placeCandidate(ranked, &extra[i], at, navigationKey)
		if added && at == pos {
			pos++
		}
	}
	scoreByPosition(ranked)
	return ranked
}
