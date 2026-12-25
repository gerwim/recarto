package graph

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding/minilm"
)

// Body matches are useful for locating an implementation. Usage questions
// ("How do I ...?") and explicit navigation retain the API ranking.
var implementationLead = regexp.MustCompile("(?i)" + sentenceLead + `(?:where|what|when|why)\s+`)

type sourcePolicy uint8

const (
	declarationsOnly sourcePolicy = iota
	additionalLocation
	combineRankings
	confirmedLocations
)

// A call coordinating the topic or a documented rule can already explain
// the process. A documented API or a pair of related operations can still
// benefit from one implementation, without losing the lead definitions.
func (q conceptQuery) sourcePolicy(ranked []*conceptHit) sourcePolicy {
	if !q.explain {
		if len(ranked) > 0 && q.question && q.hints.process(q.text, q.intent) && implementationLead.MatchString(q.text) {
			return additionalLocation
		}
		return declarationsOnly
	}
	policy := combineRankings
	for i, h := range ranked[:min(questionWindow, len(ranked))] {
		b := h.behavior
		if b == nil {
			continue
		}
		if b.coherence > 0 && b.scope.count() >= 2 || b.rule() && b.doc.count() == len(q.words) {
			return declarationsOnly
		}
		// A request can deliberately name the wrapper and its scope.
		// Keep that declaration when the underlying operation accounts
		// for only part of the question.
		if i == 0 && b.name.count() >= 2 && b.scope.count() == len(q.words) {
			policy = additionalLocation
		}
		if i == 0 && b.doc.count()*2 >= len(q.words) && (b.doc&^b.name).count() >= 2 {
			policy = additionalLocation
		}
		if i == 1 && ranked[0].behavior != nil && ranked[0].result.peerMethod(h.result) {
			first := ranked[0].behavior.name
			if first&^b.name != 0 && b.name&^first != 0 {
				policy = additionalLocation
			}
		}
	}
	return policy
}

// Plan expansions from the declaration results before fusing any
// additional evidence. In particular a passage and a document produced
// by the same fallback must not vouch for each other.
type conceptExpansion struct {
	policy    sourcePolicy
	documents bool
	passages  bool
	calls     bool
}

func (q conceptQuery) expansion(ranked []*conceptHit, mode semanticMode) conceptExpansion {
	p := conceptExpansion{policy: q.sourcePolicy(ranked)}
	if mode != contextualSimilarity || !q.openQuestion() {
		return p
	}
	// A question may start with a condition or ask for a yes/no
	// decision. Expand those only when the leading result lacks
	// support in its name, owner and path.
	if !processQuestion.MatchString(q.text) {
		if !strings.HasSuffix(q.text, "?") {
			return p
		}
		if len(ranked) > 0 {
			if newConceptRanker(q, nil).describe(ranked[0]).scope != 0 {
				return p
			}
			p.policy = additionalLocation
		}
	}
	p.calls = q.explain || implementationLead.MatchString(q.text)
	p.documents = q.needsSemanticCandidates(ranked, p.policy)
	if q.explain {
		// Corroborated calls and rich scopes already distinguish the
		// implementation. Recheck weaker, more ambiguous descriptions.
		p.passages = p.policy == combineRankings && (len(ranked) == 0 || ranked[0].behavior == nil || ranked[0].behavior.scope.count() < 3)
	} else if p.documents {
		// In the absence of a declaration, a body needs independent
		// confirmation. Keep usage questions on the API lookup path.
		if len(ranked) == 0 && !howQuestion.MatchString(q.text) {
			p.policy = confirmedLocations
		}
		p.passages = p.policy == additionalLocation || p.policy == confirmedLocations
	}
	return p
}

// Select each retrieval path from the original declarations. Extra
// candidates must never count as independent grounds for opening a page.
func (e *Engine) expandConcept(ctx context.Context, wt, lang string, r *conceptRanker, ranked []*conceptHit, hits []conceptHit, eligible []*conceptHit, mode semanticMode) ([]*conceptHit, error) {
	plan := r.query.expansion(ranked, mode)
	var lexicalSet, eligibleSet map[string]bool
	if len(hits) > 0 {
		lexicalSet = make(map[string]bool, len(hits))
		for i := range hits {
			if hits[i].result.NodeID != "" && !hits[i].result.IsTest() {
				lexicalSet[hits[i].result.NodeID] = true
			}
		}
	}
	if len(eligible) > 0 {
		eligibleSet = make(map[string]bool, len(eligible))
		for _, h := range eligible {
			if h.result.NodeID != "" && !h.result.IsTest() {
				eligibleSet[h.result.NodeID] = true
			}
		}
	}
	var recall semanticRecall
	var err error
	if plan.documents {
		recall, err = e.semanticHits(ctx, wt, lang, r, len(productionHits(ranked)) > 0, lexicalSet)
		if err != nil {
			return nil, err
		}
	}
	docs := recall.selected
	if plan.documents {
		traceSearch(ctx, "confirmed", docs)
	}
	// A confirmed description already answers a fallback lookup.
	// Retain the source comparison for implementation questions.
	if plan.policy == confirmedLocations && !plan.calls && len(docs) > 0 {
		return addSemantic(nil, docs), nil
	}
	checkout := sourceCheckout{worktree: wt}
	if plan.calls {
		for _, h := range productionHits(ranked[:min(questionWindow, len(ranked))]) {
			checkout.include(h.result.Path)
		}
		for i := range min(semanticSlots, len(docs)) {
			checkout.include(docs[i].result.Path)
		}
	}
	ranked, err = e.addSourceEvidence(ctx, &checkout, lang, r, ranked, plan, lexicalSet, eligibleSet)
	if err != nil {
		return nil, err
	}
	ranked = addSemantic(ranked, docs)
	traceSearch(ctx, "merged", ranked)
	if plan.calls {
		ranked, err = e.reviewNeighbors(ctx, &checkout, r, ranked)
		if err != nil {
			return nil, err
		}
	}
	if mode == contextualSimilarity {
		return e.compareOperations(ctx, r, ranked, hits, recall.candidates)
	}
	return ranked, nil
}

func (e *Engine) addSourceEvidence(ctx context.Context, checkout *sourceCheckout, lang string, r *conceptRanker, ranked []*conceptHit, plan conceptExpansion, lexicalSet, eligibleSet map[string]bool) ([]*conceptHit, error) {
	policy := plan.policy
	if policy == declarationsOnly {
		return ranked, nil
	}
	ranking := r.sourceRanking(policy, len(ranked) > 0)
	if plan.passages && ranking.semantic != nil {
		if model := minilm.Default(); model != nil {
			ranking.passages = &passageWindow{model: model, descriptions: &e.descriptions, unanchored: len(ranked) == 0, lexical: lexicalSet, eligible: eligibleSet}
		}
	}
	if policy == confirmedLocations && ranking.passages == nil {
		return ranked, nil
	}
	extra, err := e.sourceHits(ctx, checkout, lang, ranking)
	traceSearch(ctx, "source", extra)
	if err != nil || len(extra) == 0 {
		return ranked, err
	}
	if policy == additionalLocation {
		if ranking.semantic == nil {
			return supplementSources(ranked, extra), nil
		}
		// An implementation location can accompany a strong API answer.
		// Keep the leading declarations together, including near ties.
		if extra[0].result.Score < 1 {
			return ranked, nil
		}
		order := sourceFusion{preserve: leadingDeclarations(ranked), offset: 2, weight: 1}
		if !r.query.explain {
			order.lexical = newConceptRanker(r.query, nil)
		}
		return fuseSources(ranked, extra, order), nil
	}
	if ranking.semantic != nil {
		// When explaining a process, a verified operation can be the
		// primary answer. Let agreement with a declaration outweigh it.
		ranked = fuseSources(ranked, extra, sourceFusion{offset: 1, weight: 1.2})
		coverImplementations(ranked)
		return ranked, nil
	}
	return fuseSources(ranked, extra, sourceFusion{offset: 2, weight: .8}), nil
}

// A request for an implementation can still be answered directly by
// several closely related API variants. Keep at least the first two
// declarations and extend that group while scores stay within 10% of
// the leader. Compare only scores from the same reranking window.
func leadingDeclarations(ranked []*conceptHit) int {
	top := ranked[:min(len(ranked), questionWindow)]
	keep := min(2, len(top))
	for keep < len(top) && top[keep].priority == top[0].priority && top[keep].result.Score >= .9*top[0].result.Score {
		keep++
	}
	return keep
}

// Reserve at most the last place in a five-result page for an operation
// that matches both in the name and in the body. Prefer the original
// graph hit with its links when the same definition is already present.
func supplementSources(ranked []*conceptHit, extra []conceptHit) []*conceptHit {
	pos := min(4, len(ranked))
	for i := range extra {
		h := &extra[i]
		if h.behavior.name == 0 {
			continue
		}
		var added bool
		ranked, added = placeCandidate(ranked, h, pos, symbolKey)
		if added {
			scoreByPosition(ranked)
			break
		}
	}
	return ranked
}

// A second retrieval path may promote an existing result only when the
// definition and the indexed file revision agree. Keep the original hit
// so it retains any verified graph relationships.
func placeCandidate(ranked []*conceptHit, h *conceptHit, pos int, key func(SearchResult) string) ([]*conceptHit, bool) {
	want := key(h.result)
	at := slices.IndexFunc(ranked, func(p *conceptHit) bool { return key(p.result) == want })
	if at >= 0 {
		if at < pos || !sameSource(ranked[at], h) {
			return ranked, false
		}
		h = ranked[at]
		ranked = slices.Delete(ranked, at, at+1)
	}
	return slices.Insert(ranked, pos, h), true
}

func scoreByPosition(ranked []*conceptHit) {
	for i, h := range ranked {
		h.result.Score = 1 / float64(i+1)
	}
}

func sameSource(a, b *conceptHit) bool {
	return a.result.NodeID == b.result.NodeID && a.result.fileHash == b.result.fileHash
}

type sourceFusion struct {
	lexical        *conceptRanker
	preserve       int
	offset, weight float64
}

// Source coverage and declaration relevance use different units. Combine
// their ranks. Credit agreement only on the same definition and indexed
// file version. A namesake or another overload cannot lend it support.
func fuseSources(lexical []*conceptHit, source []conceptHit, order sourceFusion) []*conceptHit {
	original := slices.Clone(lexical)
	head := min(order.preserve, len(lexical))
	declared := min(questionPage, len(lexical))
	known := make(map[string]*conceptHit, len(lexical))
	for i, h := range lexical {
		known[navigationKey(h.result)] = h
		h.result.Score = 1 / (order.offset + float64(i))
	}
	var implementation *conceptHit
	hasOverloadPage := head >= questionPage && pageHasSignatureOrDuplicate(lexical[:head])
	for i := range source {
		h := &source[i]
		boost := order.weight / (order.offset + float64(i))
		key := navigationKey(h.result)
		if present := known[key]; present != nil {
			if sameSource(present, h) {
				present.result.Score += boost
				if present.behavior != nil && h.behavior != nil {
					present.behavior.expression = h.behavior.expression
				}
				if i == 0 && present.priority == 0 {
					implementation = present
				}
			}
			continue
		}
		h.result.Score = boost
		known[key] = h
		lexical = append(lexical, h)
		if implementation == nil && hasOverloadPage && i < 2 && h.priority == 0 &&
			h.result.form != 0 && h.result.Path == original[0].result.Path &&
			h.result.fileHash == original[0].result.fileHash {
			implementation = lexical[len(lexical)-1]
		}
	}
	if head > 0 && order.lexical != nil {
		best := order.lexical.leadImplementation(lexical[:declared])
		if best >= head {
			head++ // Retain every original leading declaration.
		}
		if best != 0 {
			moveHit(lexical, best, 0)
		}
	}
	// Keep the first pair together after any promotion.
	// Within that group, a confirmed body can break a near tie.
	if head > 2 {
		slices.SortStableFunc(lexical[2:head], compareConcepts)
	}
	slices.SortStableFunc(lexical[head:], compareConcepts)
	// A full page of near ties can hide even the best verified body.
	// Allow one place for an independently ranked declaration in a
	// leading file (or the concrete file implementing a bodyless
	// leading contract) if its fused score beats the last visible result.
	if head >= questionPage && implementation != nil &&
		implementation.result.Score > lexical[questionPage-1].result.Score &&
		leadingImplementationFile(implementation.result.Path, lexical, original) {
		if at := slices.Index(lexical, implementation); at >= questionPage {
			moveHit(lexical, at, questionPage-1)
		}
	}
	if head > 0 {
		scoreByPosition(lexical)
	}
	return lexical
}

func leadingImplementationFile(path string, lexical, original []*conceptHit) bool {
	if path == lexical[0].result.Path || len(lexical) > 1 && path == lexical[1].result.Path {
		return true
	}
	limit := min(questionPage, len(original))
	for _, lead := range original[:limit] {
		if lead.priority != 0 || lead.result.form != 0 || !isOperationKind(lead.result.Kind) {
			continue
		}
		for _, peer := range original {
			if peer.priority == 0 && peer.result.Path == path && peer.result.form != 0 &&
				peer.result.Kind == lead.result.Kind && peer.result.Name == lead.result.Name {
				return true
			}
		}
	}
	return false
}

func pageHasSignatureOrDuplicate(hits []*conceptHit) bool {
	seen := make(map[string]bool, len(hits))
	for _, h := range hits {
		if h.result.form == 0 {
			return true
		}
		key := symbolKey(h.result)
		if seen[key] {
			return true
		}
		seen[key] = true
	}
	return false
}

// A single named term can leave a well-documented wrapper in front
// of the requested operation. Consider only declarations on the
// original page that also ranked in verified source. Only agreement
// on the same definition can beat the leading reciprocal rank.
func (r *conceptRanker) leadImplementation(hits []*conceptHit) int {
	if len(hits) < 2 || hits[0].priority != 0 || r.describe(hits[0]).scope.count() > 1 {
		return 0
	}
	best := 0
	for i, h := range hits {
		if h.priority != 0 || h.result.Score <= hits[best].result.Score {
			continue
		}
		b := r.describe(h)
		if b.name != 0 && b.scope.count() >= 2 {
			best = i
		}
	}
	return best
}
