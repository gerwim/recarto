package graph

import "github.com/gerwim/recarto/internal/parse"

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
	unique := make(map[string]*conceptHit)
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
			if _, ok := unique[b.node.key]; ok {
				unique[b.node.key] = nil
			} else {
				unique[b.node.key] = h
			}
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
