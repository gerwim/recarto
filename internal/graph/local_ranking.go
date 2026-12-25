package graph

import (
	"context"
	"slices"

	"github.com/gerwim/recarto/internal/embedding/minilm"
	"github.com/gerwim/recarto/internal/parse"
)

// A neighboring operation may explain what the results do together.
// Compare it against the same fields, live source and contextual model as
// the current page. Missing or stale evidence leaves the page untouched.
func (e *Engine) reviewNeighbors(ctx context.Context, checkout *sourceCheckout, r *conceptRanker, ranked []*conceptHit) ([]*conceptHit, error) {
	top := productionHits(ranked[:min(questionWindow, len(ranked))])
	if len(top) < questionPage || len(r.pooled) == 0 {
		return ranked, nil
	}
	model := minilm.Default()
	if model == nil {
		return ranked, nil
	}
	ops, err := e.localOperations(ctx, checkout.worktree, top)
	traceSearch(ctx, "neighbors", ops)
	if err != nil || len(ops) <= questionPage {
		return ranked, err
	}
	var page operationPage
	extra, err := page.score(ctx, checkout, r, top, ops)
	if err != nil || len(extra) == 0 || slices.Contains(page[:], nil) {
		return ranked, err
	}

	// An operation supported only by its documentation can only replace
	// an unnamed hit with no code matches. Avoid spending the contextual
	// window on these operations if no such slot is open.
	if !slices.ContainsFunc(page[2:], func(h *linkedOperation) bool {
		return h.body == 0 && h.behavior.name == 0
	}) {
		extra = slices.DeleteFunc(extra, func(h *linkedOperation) bool { return h.body == 0 })
		if len(extra) == 0 {
			return ranked, nil
		}
	}
	slices.SortStableFunc(extra, func(a, b *linkedOperation) int { return compareConcepts(&a.conceptHit, &b.conceptHit) })
	extra = extra[:min(questionWindow, len(extra))]
	contenders := slices.Concat(page[2:], extra)
	shortlist := make([]*conceptHit, len(contenders))
	for i, op := range contenders {
		shortlist[i] = &op.conceptHit
	}
	query, docs := r.encodeWords(ctx, &e.descriptions, model, shortlist, semanticDescription)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	for i, op := range contenders {
		op.semantic = similarity(query, docs[i])
		op.result.Score += op.semantic
	}
	at, replacement := page.selectNeighbor(extra)
	traceSearch(ctx, "contenders", shortlist)
	if replacement == nil {
		return ranked, nil
	}
	ranked, added := placeCandidate(ranked, &replacement.conceptHit, questionPage, navigationKey)
	if added {
		displaced := ranked[at]
		copy(ranked[at:questionPage], ranked[at+1:questionPage+1])
		ranked[questionPage] = displaced
		scoreByPosition(ranked)
	}
	return ranked, nil
}

type operationPage [questionPage]*linkedOperation

const pageMask = 1<<questionPage - 1

func (page *operationPage) score(ctx context.Context, checkout *sourceCheckout, ranker *conceptRanker, top []*conceptHit, ops []linkedOperation) ([]*linkedOperation, error) {
	scoring := ranker.sourceRanking(combineRankings, true)
	known := make(map[string]int, questionPage)
	for i, h := range top[:questionPage] {
		known[navigationKey(h.result)] = i
	}
	var files []sourceCandidate
	var degree localDegree
	byPath := make(map[string][]*linkedOperation)
	for i := range ops {
		op := &ops[i]
		degree.count(op)
		path := op.result.Path
		if len(byPath[path]) == 0 {
			files = append(files, sourceCandidate{path: path, hash: op.result.fileHash})
		}
		byPath[path] = append(byPath[path], op)
	}

	var extra []*linkedOperation
	budget := 2 * MaxEvidenceBytes
	err := checkout.scan(ctx, files, func(file sourceCandidate, src []byte) {
		for _, op := range byPath[file.path] {
			slot, onPage := known[navigationKey(op.result)]
			support := degree.support(op)
			// Outside the first page, require a focused link or several votes.
			if !onPage && op.links()&pageMask == 0 && support < 1.0/3 {
				continue
			}
			if op.end <= op.start || op.end > uint(len(src)) || op.end-op.start > uint(min(maxEvidenceBody, budget)) {
				continue
			}
			body := src[op.start:op.end]
			budget -= len(body)
			match := scoring.lexical.matchSource(body)
			b := scoring.lexical.describe(&op.conceptHit)
			op.body = match.words
			if onPage {
				if !sameSource(top[slot], &op.conceptHit) {
					continue
				}
				page[slot] = op
			} else {
				direct := op.body != 0 && ((op.body|b.scope).count() >= 2 ||
					op.body&b.name != 0 && op.connectsPage())
				documented := op.body == 0 && op.links()&pageMask != 0 && b.scope != 0 && b.doc.count() >= 2
				if !direct && !documented {
					continue
				}
				extra = append(extra, op)
			}
			score := scoring.semantic.scoreFields(&op.conceptHit, 0).score
			score += scoring.semantic.implementationScore(&op.conceptHit, match, 0)
			// A single direct call is worth less than a full contextual
			// match. Several callers can corroborate an operation, up to
			// that same ceiling. A popular helper cannot win on votes alone.
			op.result.Score = score + min(1, .8*support)
			op.behavior = b
		}
	})
	return extra, err
}

func (op *linkedOperation) links() uint16        { return op.callers | op.callees }
func (op *linkedOperation) coverage() topicWords { return op.behavior.scope | op.body }

// A caller and a distinct delegate on the page corroborate an intermediate
// step. A call cycle between two operations doesn't supply both votes.
func (op *linkedOperation) connectsPage() bool {
	callers, callees := op.callers&pageMask, op.callees&pageMask
	return callers != 0 && callees != 0 && callers&callees == 0
}

type pageTopics struct {
	matches, names, docs topicWords
}

// Keep the first two results. When considering a replacement, compare
// the topics it adds and removes relative to the rest of the page.
func (page operationPage) selectNeighbor(extra []*linkedOperation) (int, *linkedOperation) {
	var selected *linkedOperation
	var pos int
	var scope topicWords
	strongest := companionSimilarity
	for _, h := range page {
		scope |= h.behavior.scope
		strongest = max(strongest, h.semantic)
	}

	var best float64
	for i := 2; i < len(page); i++ {
		out := page[i]
		var kept pageTopics
		for j, h := range page {
			if j != i {
				kept.matches |= h.coverage()
				kept.names |= h.behavior.name
				kept.docs |= h.behavior.doc
			}
		}
		for _, in := range extra {
			if !in.canReplace(out, i, kept) {
				continue
			}
			added := (in.behavior.name &^ kept.names).count()
			lost := (out.behavior.name &^ kept.names).count()
			novelty := added - lost
			if out.behavior.name != 0 && page.repeats(in, i) {
				novelty--
			}
			gain := in.result.Score - out.result.Score + .15*float64(novelty)
			// Require a clear margin to displace matching code unless
			// the strongest contextual match supplies a missing name
			// or a more specific implementation replaces a repeated one.
			novel := in.behavior.name&^scope != 0 && in.semantic >= strongest && in.semantic > out.semantic
			refines := lost == 0 && in.moreSpecific(out, i)
			if out.body != 0 && !novel && !refines {
				gain -= .5
			}
			if gain > best {
				best = gain
				pos = i
				selected = in
			}
		}
	}
	return pos, selected
}

// A linked implementation can explain more of the same named action.
// Require the contextual match to agree with the additional code evidence.
func (in *linkedOperation) moreSpecific(out *linkedOperation, pos int) bool {
	return in.links()&pageMask&^(1<<pos) != 0 &&
		in.semantic >= companionSimilarity && in.semantic > out.semantic &&
		out.behavior.name != 0 && out.behavior.name == in.behavior.name &&
		out.body != in.body && out.body&^in.body == 0
}

// A caller and its delegate can have the same operation name plus
// a qualifier. If one already covers the other's evidence, charge
// the cost of a repeated name before displacing another named action.
func (page operationPage) repeats(in *linkedOperation, pos int) bool {
	if in.behavior.name == 0 {
		return false
	}
	for j, op := range page {
		if j == pos || in.links()&(1<<j) == 0 || op.result.Path != in.result.Path {
			continue
		}
		a, b := in.behavior, op.behavior
		if a.name != b.name || a.scope != b.scope || in.body&^op.body != 0 || a.doc&^b.doc != 0 {
			continue
		}
		x, y := queryWords(in.result.QualifiedName, 36), queryWords(op.result.QualifiedName, 36)
		if n := min(len(x), len(y)); n >= 2 && slices.Equal(x[:n], y[:n]) {
			return true
		}
	}
	return false
}

// Require a connection beyond the result we're displacing.
func (in *linkedOperation) canReplace(out *linkedOperation, pos int, kept pageTopics) bool {
	if in.links()&^(1<<pos) == 0 || in.body.count() < out.body.count() {
		return false
	}
	if in.body != 0 && in.coverage().count() == 1 {
		// A single word may name the missing step between two results.
		// Keep both endpoints and all topics, including documented ones.
		return out.body == 0 && out.behavior.name == 0 &&
			in.connectsPage() && in.links()&(1<<pos) == 0 &&
			in.behavior.name&kept.matches&^kept.names != 0 &&
			(out.coverage()|out.behavior.doc)&^kept.matches == 0
	}
	covered := kept.matches | in.coverage()
	if out.body == 0 {
		// If there is no code match, preserve even terms that occur
		// only in the documentation. Never remove an explicit name.
		covered |= kept.docs | in.behavior.doc
		return out.behavior.name == 0 && in.behavior.scope != 0 &&
			in.semantic >= companionSimilarity && in.semantic > out.semantic &&
			(out.coverage()|out.behavior.doc)&^covered == 0
	}
	if out.coverage()&^covered != 0 {
		return false
	}
	if out.behavior.doc&^(covered|kept.docs|in.behavior.doc) != 0 {
		return false
	}
	if out.behavior.doc.count() >= 3 && out.behavior.doc&out.behavior.name&^in.behavior.name != 0 {
		return false
	}
	// A trivial wrapper of another visible result also needs a
	// distinct named topic to displace matching code.
	wraps := in.result.form == parse.BodySimple && in.callees&pageMask&^(1<<pos) != 0
	return !wraps || in.behavior.name&^kept.names != 0
}
