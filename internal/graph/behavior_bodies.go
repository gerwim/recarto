package graph

import (
	"slices"

	"github.com/gerwim/recarto/internal/parse"
)

// Among the retrieved candidates, only a single body can represent a
// group of overloads. A second body makes the choice ambiguous.
type candidateBodies map[string]*conceptHit

func (b candidateBodies) add(key string, h *conceptHit) {
	if _, seen := b[key]; seen {
		b[key] = nil
	} else {
		b[key] = h
	}
}

// Navigation folds overloads within a file. For an unscoped question,
// keep the rank of the documented signature and use the implementation
// for all coordinates and links. Behavior searches handle this earlier
// when they compare the evidence across the whole operation.
func preferLocalBodies(hits []conceptHit, out []SearchResult) {
	var bodies candidateBodies
	for i, r := range out {
		if r.form != parse.BodyUnknown || r.DirectMatch() || !isOperationKind(r.Kind) {
			continue
		}
		if bodies == nil {
			bodies = make(candidateBodies)
			for j := range hits {
				h := &hits[j]
				if h.result.form != parse.BodyUnknown {
					bodies.add(navigationKey(h.result), h)
				}
			}
		}
		h := bodies[navigationKey(r)]
		if h == nil {
			continue
		}
		b := h.result
		if b.fileHash == r.fileHash && b.Kind == r.Kind && b.Language == r.Language && b.Name == r.Name && b.isTest == r.isTest {
			b.Score = r.Score
			out[i] = b
		}
	}
}

// A question can match documentation on an overload more closely
// than the actual code. Keep the rank of the logical symbol when
// only one body in the candidate set can supply its implementation.
func compareBodies(hits []conceptHit) {
	type family struct {
		language    string
		name, scope topicWords
	}
	group := func(h *conceptHit) family {
		return family{h.result.Language, h.behavior.name, h.behavior.scope}
	}
	type forms struct{ withBody, withoutBody bool }
	peers := make(map[family]forms)
	unique := make(candidateBodies)
	for i := range hits {
		h := &hits[i]
		b := h.behavior
		if b == nil || !b.node.operation() {
			continue
		}
		key := group(h)
		f := peers[key]
		if h.result.form == parse.BodyUnknown {
			f.withoutBody = true
		} else {
			f.withBody = true
			unique.add(b.node.key, h)
		}
		peers[key] = f
	}
	for i := range hits {
		h := &hits[i]
		b := h.behavior
		if b == nil || !b.node.operation() {
			continue
		}
		if impl := unique[b.node.key]; impl != nil && b.canUseBody(impl) {
			b.definition = impl
			h = impl
		}

		// Compare peers only when a possible signature competes with
		// an implementation for both a named action and its subject.
		// A short body on its own can state the entire rule.
		f := peers[group(h)]
		if b.name == 0 || b.scope&^b.name == 0 || !f.withBody || !f.withoutBody {
			continue
		}
		switch h.result.form {
		case parse.BodyUnknown:
			b.bodySignal = -1
		case parse.BodyCompound:
			b.bodySignal = 1
		}
	}
}

// A small facade may simply call a more complete definition with the
// same name. The target needs a single resolved site from the facade,
// independent support and coverage of the facade's query terms.
func (index behaviorIndex) implementation(b *behaviorEvidence) *behaviorEvidence {
	n := b.node
	if n.result.form != parse.BodySimple || b.name == 0 || len(n.calls) != 1 {
		return nil
	}
	site := n.calls[0]
	to := index[site.target]
	if len(site.additional) > 0 || to == nil || !to.node.operation() || to.scope.count() < 2 {
		return nil
	}
	from, target := n.result, to.node.result
	if target.form != parse.BodyCompound || from.Name != target.Name || from.Language != target.Language {
		return nil
	}
	if site.confidence < .8 && from.Path != target.Path {
		return nil
	}
	if b.scope&^to.scope != 0 || b.doc&^(to.doc|to.scope) != 0 {
		return nil
	}
	return to
}

// A named platform or module must not be lost when folding overloads.
func (b *behaviorEvidence) canUseBody(impl *conceptHit) bool {
	r := b.node.result
	return r.form == parse.BodyUnknown && r.Kind == impl.result.Kind &&
		r.Language == impl.result.Language && b.scope&^impl.behavior.scope == 0
}

// Collapse overloads before the semantic window so repeated definitions
// cannot crowd out complementary evidence.
func shortlistBehavior(hits []*conceptHit) []*conceptHit {
	seen := make(map[string]bool, len(hits))
	out := hits[:0]
	for _, h := range hits {
		key := symbolKey(h.result)
		if seen[key] {
			continue
		}
		seen[key] = true
		// Prefer a definition with executable evidence over a bare
		// overload. Keep the rank of the logical symbol, but all source
		// coordinates and links must come from the chosen definition.
		if b := h.behavior; b != nil && b.definition != nil {
			target := *b.definition
			target.result.Score = h.result.Score
			target.priority = h.priority
			h = &target
		}
		out = append(out, h)
	}
	return out
}

// The source and declaration lists can each have a different leading
// definition of the same operation. Resolve those choices before cutting
// the page, while the actual definitions and graph links are still here.
func coverImplementations(hits []*conceptHit) {
	hits = productionHits(hits[:min(questionWindow, len(hits))])
	if len(hits) < 2 {
		return
	}
	// Prefer the more specific implementation of the leading action. Move
	// the whole hit, never the score or call edges of another definition.
	lead := hits[0]
	for i, h := range hits[1:] {
		if coversOperation(h, lead) && (h.behavior.scope != lead.behavior.scope || lead.result.form == parse.BodySimple) {
			moveHit(hits, i+1, 0)
			break
		}
	}
	// A facade which only repeats the action and context of a better
	// implementation can wait until other operations have been shown.
	var deferred [questionWindow]*conceptHit
	kept, n := hits[:0], 0
	for _, h := range hits {
		if h.result.form == parse.BodySimple && slices.ContainsFunc(kept, func(p *conceptHit) bool { return coversOperation(p, h) }) {
			deferred[n] = h
			n++
			continue
		}
		kept = append(kept, h)
	}
	copy(hits[len(kept):], deferred[:n])
	promoteCallee(kept)
}

// Only rearrange the leading production tier. Moving a facade down must
// never bring a test or a generated operation ahead of it.
func productionHits(hits []*conceptHit) []*conceptHit {
	for i, h := range hits {
		if h.priority != 0 {
			return hits[:i]
		}
	}
	return hits
}

func promoteCallee(hits []*conceptHit) {
	// A resolved neighbour can break a tie among independently supported
	// answers. It must add a term beyond the leading operation's scope.
	// No edge or confidence is created or changed by this preference.
	lead := hits[0].behavior
	if lead == nil {
		return
	}
	for i, h := range hits[1:] {
		b := h.behavior
		if b == nil || b.scope&^lead.scope == 0 || !b.node.operation() {
			continue
		}
		if slices.ContainsFunc(lead.node.calls, func(site overviewCall) bool { return site.target == h.result.NodeID }) {
			moveHit(hits, i+1, 1)
			break
		}
	}
}

func coversOperation(impl, other *conceptHit) bool {
	a, b := impl.result, other.result
	if a.form != parse.BodyCompound || a.Name != b.Name || a.Language != b.Language || a.Kind != b.Kind {
		return false
	}
	x, y := impl.behavior, other.behavior
	// A single expression can make the requested decision itself.
	// A longer namesake must cover the extra terms in its declaration
	// or links before we can treat that expression as a facade.
	return x != nil && y != nil && y.name != 0 && y.scope&^x.scope == 0 &&
		y.expression&^(x.scope|x.doc|x.via) == 0 &&
		y.via&^(x.via|x.scope) == 0 && y.doc&^(x.doc|x.scope) == 0
}
