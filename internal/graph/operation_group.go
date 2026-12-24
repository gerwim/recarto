package graph

import (
	"context"
	"strings"

	"github.com/gerwim/recarto/internal/embedding/minilm"
	"github.com/gerwim/recarto/internal/parse"
)

type operationGroup struct {
	path, hash       string
	name, scope, doc topicWords
}

func documentedOperation(h *conceptHit) bool {
	s := h.result
	return isOperationKind(s.Kind) && s.form != parse.BodyUnknown && ValueTier(s) == 0 && h.documentation != ""
}

// When most of the page has identical lexical support in one file,
// short descriptions often repeat the same API boilerplate. Compare
// those operations with alternatives using more of their contract.
func (r *conceptRanker) repeatedOperations(page []*conceptHit, seen map[string]bool) []int {
	groups := map[operationGroup][]int{}
	var repeated []int
	for i, h := range page {
		s := h.result
		k := navigationKey(s)
		if seen[k] {
			return nil // leave the page intact until navigation collapses overloads
		}
		seen[k] = true
		if !documentedOperation(h) {
			continue
		}
		b := r.describe(h)
		id := operationGroup{s.Path, s.fileHash, b.name, b.scope, b.doc}
		groups[id] = append(groups[id], i)
		if len(groups[id]) > len(page)/2 {
			repeated = groups[id]
		}
	}
	return repeated
}

func operationDocument(h *conceptHit) string {
	doc := strings.Fields(h.documentation)
	return strings.Join(searchWords(h.result.QualifiedName, 12), " ") + ". " + strings.Join(doc[:min(32, len(doc))], " ")
}

// Reuse the two retrieval windows. Never read more files or widen
// the search to another revision. Limit contextual work to one batch.
func (e *Engine) compareOperations(ctx context.Context, r *conceptRanker, ranked []*conceptHit, pools ...[]conceptHit) ([]*conceptHit, error) {
	if len(ranked) < questionPage || r.model == nil || r.query.explain || !r.query.openQuestion() {
		return ranked, nil
	}
	lexical := newConceptRanker(r.query, nil)
	seen := map[string]bool{}
	group := lexical.repeatedOperations(ranked[:questionPage], seen)
	if len(group) == 0 {
		return ranked, nil
	}

	peer := ranked[group[0]].result
	var window []*conceptHit
	for _, pos := range group {
		window = append(window, ranked[pos])
	}
	for _, pool := range pools {
		before := len(window)
		for i := range pool {
			h := &pool[i]
			s := h.result
			if s.Path != peer.Path || s.fileHash != peer.fileHash || !documentedOperation(h) {
				continue
			}
			key := navigationKey(s)
			if seen[key] {
				continue
			}
			seen[key] = true
			b := lexical.describe(h)
			if b.doc.count() < 2 || b.doc&^b.name == 0 {
				continue
			}
			window = append(window, h)
			if len(window)-before == questionWindow {
				break
			}
		}
	}
	if len(window) == len(group) {
		return ranked, nil
	}
	model := minilm.Default()
	if model == nil {
		return ranked, nil
	}
	query, docs := e.descriptions.encode(ctx, model, strings.Join(r.query.words, " "), window, operationDocument)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return replaceOperation(ranked, group, window, query, docs), nil
}

func replaceOperation(ranked []*conceptHit, group []int, window []*conceptHit, query []float32, docs [][]float32) []*conceptHit {
	// Protect both leading answers. Require a clear semantic margin over
	// the weakest remaining peer, with ties going to the existing order.
	const margin = .10
	low, high := 1.0, companionSimilarity
	drop, pick := -1, -1
	for i, v := range docs {
		sim := similarity(query, v)
		if i < len(group) {
			if len(v) > 0 && group[i] >= 2 && sim <= low {
				low, drop = sim, group[i]
			}
		} else if sim > high {
			high, pick = sim, i
		}
	}
	if drop < 0 || pick < 0 || high < low+margin {
		return ranked
	}
	next, ok := placeCandidate(ranked, window[pick], questionPage, navigationKey)
	if !ok {
		return ranked
	}
	next[questionPage], next[drop] = next[drop], next[questionPage]
	scoreByPosition(next)
	return next
}
