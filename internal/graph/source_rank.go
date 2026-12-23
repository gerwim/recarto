package graph

import (
	"context"
	"regexp"
	"slices"

	"github.com/gerwim/recarto/internal/terms"
)

// Body matches are useful for locating an implementation. Usage questions
// ("How do I ...?") and explicit navigation retain the API ranking.
var implementationLead = regexp.MustCompile("(?i)" + terms.RequestLead + `(?:where|what|when)\s+`)

type sourcePolicy uint8

const (
	declarationsOnly sourcePolicy = iota
	additionalLocation
	combineRankings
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

func (e *Engine) addSourceEvidence(ctx context.Context, wt, lang string, q conceptQuery, ranked []*conceptHit) ([]*conceptHit, error) {
	policy := q.sourcePolicy(ranked)
	if policy == declarationsOnly {
		return ranked, nil
	}

	// Supporting locations and fallback without any declarations need
	// stronger evidence. Compare word families in bodies on both routes.
	minimum := 2
	if policy == additionalLocation || len(ranked) == 0 {
		minimum = 3
	}
	q.explain = true
	extra, err := e.sourceHits(ctx, wt, lang, q, minimum)
	if err != nil {
		return nil, err
	}
	if policy == additionalLocation {
		return supplementSources(ranked, extra), nil
	}
	return fuseSources(ranked, extra), nil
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
		key := symbolKey(h.result)
		at := slices.IndexFunc(ranked, func(p *conceptHit) bool { return symbolKey(p.result) == key })
		if at >= 0 {
			if at < pos || !sameSource(ranked[at], h) {
				continue
			}
			h = ranked[at]
			ranked = slices.Delete(ranked, at, at+1)
		}
		ranked = slices.Insert(ranked, pos, h)
		for j, hit := range ranked {
			hit.result.Score = 1 / float64(1+j)
		}
		break
	}
	return ranked
}

func sameSource(a, b *conceptHit) bool {
	return a.result.NodeID == b.result.NodeID && a.result.fileHash == b.result.fileHash
}

// Source coverage and declaration relevance use different units. Combine
// their ranks only. Give graph results priority, and credit agreement
// only on the same definition and indexed file version. A namesake or
// another overload must never lend its rank to a different definition.
func fuseSources(lexical []*conceptHit, source []conceptHit) []*conceptHit {
	if len(source) == 0 {
		return lexical
	}
	known := make(map[string]*conceptHit, len(lexical))
	for i, h := range lexical {
		known[symbolKey(h.result)] = h
		h.result.Score = 1 / float64(2+i)
	}
	for i := range source {
		h := &source[i]
		boost := .8 / float64(2+i)
		key := symbolKey(h.result)
		if present := known[key]; present != nil {
			if sameSource(present, h) {
				present.result.Score += boost
			}
			continue
		}
		h.result.Score = boost
		known[key] = h
		lexical = append(lexical, h)
	}
	slices.SortStableFunc(lexical, compareConcepts)
	return lexical
}
