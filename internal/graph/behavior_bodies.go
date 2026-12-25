package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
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

// A documented public overload often allocates a buffer or default
// argument and forwards directly to a private same-named worker in the
// same file. Fold the pair onto the worker when the call is unique and
// non-recursive so shortlist deduplication keeps the executable logic.
func (index behaviorIndex) sameSymbolDelegate(b *behaviorEvidence, byID map[string]*conceptHit) *conceptHit {
	n := b.node
	from := n.result
	if from.form == parse.BodyUnknown || len(n.calls) == 0 {
		return nil
	}
	key := navigationKey(from)
	var target *conceptHit
	for _, site := range n.calls {
		if len(site.additional) > 0 {
			continue
		}
		to := index[site.target]
		if to == nil || !to.node.operation() || site.target == from.NodeID {
			continue
		}
		cand := byID[site.target]
		if cand == nil || cand.result.form == parse.BodyUnknown || cand.result.Path != from.Path || navigationKey(cand.result) != key {
			continue
		}
		if slices.ContainsFunc(to.node.calls, func(back overviewCall) bool { return back.target == from.NodeID }) {
			return nil
		}
		if target != nil && target.result.NodeID != cand.result.NodeID {
			return nil
		}
		target = cand
	}
	return target
}

// Open non-explanation questions ("Why ...", "Where ...", "What ...") do not
// build a behaviorIndex, yet a documented public overload or single-statement
// forwarding facade can still forward directly to a private worker in the same
// file. Fold verified unique non-recursive same-file delegates before source
// rank fusion so declaration and body rankings agree on the executable NodeID.
func (e *Engine) foldLocalOverloadDelegates(ctx context.Context, wt string, ranked []*conceptHit, mentioned []string) error {
	top := ranked[:min(len(ranked), 2*questionWindow)]
	ids := make([][2]string, 0, len(top))
	posByID := make(map[string]int, len(top))
	for i, h := range top {
		if h.priority != 0 || h.result.NodeID == "" || h.result.fileHash == "" || !isOperationKind(h.result.Kind) {
			continue
		}
		posByID[h.result.NodeID] = i
		ids = append(ids, [2]string{h.result.NodeID, h.result.fileHash})
	}
	if len(ids) == 0 {
		return nil
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	type replacement struct {
		srcName   string
		hit       conceptHit
		ambiguous bool
	}
	bodies := make(map[string]replacement)
	delegates := make(map[string]replacement)
	err = e.st.ReadTx(ctx, func(c store.Conn) error {
		// Step 1: Resolve bodyless overload/forward signatures (body_form=0) to
		// their unique executable definition (body_form<>0) in the same file.
		err := store.ReadRows(ctx, c, `
WITH sigs AS MATERIALIZED (
  SELECT n.id,n.file_id,n.name,n.qualified_name,n.kind,f.language,f.path,f.content_hash
    FROM json_each(?) j
    CROSS JOIN nodes n ON n.id=json_extract(j.value,'$[0]') AND n.is_test=0 AND n.body_form=0
    CROSS JOIN files f ON f.id=n.file_id AND f.worktree=? AND f.content_hash=json_extract(j.value,'$[1]')
)
SELECT s.id,s.name,b.id,b.name,b.qualified_name,b.kind,s.language,s.path,b.start_line,b.start_byte,b.end_byte,
       s.content_hash,b.signature,b.body_form
  FROM sigs s
  CROSS JOIN nodes b INDEXED BY idx_nodes_file
    ON b.file_id=s.file_id AND b.is_test=0 AND b.body_form<>0
   AND b.name=s.name AND b.qualified_name=s.qualified_name AND b.kind=s.kind`,
			func(rows *sql.Rows) error {
				for rows.Next() {
					var srcID, srcName string
					var h conceptHit
					r := &h.result
					if err := rows.Scan(&srcID, &srcName, &r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path,
						&r.Line, &h.start, &h.end, &r.fileHash, &r.Signature, &r.form); err != nil {
						return err
					}
					if prev, ok := bodies[srcID]; ok {
						if prev.hit.result.NodeID != r.NodeID {
							prev.ambiguous = true
							bodies[srcID] = prev
						}
						continue
					}
					bodies[srcID] = replacement{srcName: srcName, hit: h}
				}
				return nil
			}, string(data), wt)
		if err != nil {
			return err
		}

		// Step 2: Fold executable definitions (including those resolved from
		// Step 1) onto a unique non-recursive same-file worker delegate.
		execIDs := make([][2]string, 0, len(ids))
		seenExec := make(map[string]bool, len(ids))
		for _, pair := range ids {
			execID := pair[0]
			if rep, ok := bodies[execID]; ok {
				if rep.ambiguous {
					continue
				}
				execID = rep.hit.result.NodeID
			}
			if !seenExec[execID] {
				seenExec[execID] = true
				execIDs = append(execIDs, [2]string{execID, pair[1]})
			}
		}
		execData, err := json.Marshal(execIDs)
		if err != nil {
			return err
		}
		return store.ReadRows(ctx, c, `
WITH seed AS MATERIALIZED (
  SELECT n.id,n.file_id,n.name,n.qualified_name,n.kind,n.body_form,f.language,f.path,f.content_hash
    FROM json_each(?) j
    CROSS JOIN nodes n ON n.id=json_extract(j.value,'$[0]') AND n.is_test=0 AND n.body_form<>0
    CROSS JOIN files f ON f.id=n.file_id AND f.worktree=? AND f.content_hash=json_extract(j.value,'$[1]')
)
SELECT s.id,s.name,t.id,t.name,t.qualified_name,t.kind,s.language,s.path,t.start_line,t.start_byte,t.end_byte,
       s.content_hash,t.signature,t.body_form
  FROM seed s
  CROSS JOIN edges e INDEXED BY idx_edges_file ON e.file_id=s.file_id AND e.kind='calls' AND e.src_node_id=s.id
  CROSS JOIN edge_candidates w ON w.edge_id=e.id AND w.dst_node_id=e.dst_node_id
  CROSS JOIN nodes t ON t.id=e.dst_node_id AND t.file_id=s.file_id AND t.is_test=0 AND t.body_form<>0
 WHERE e.dst_node_id<>s.id AND w.confidence>=0.4 AND t.kind=s.kind
   AND (
     (t.name=s.name AND t.qualified_name=s.qualified_name)
     OR (
       s.body_form=1 AND t.body_form=2 AND length(s.name)>=3
       AND instr(lower(t.name), lower(s.name))>0
       AND NOT EXISTS (
         SELECT 1 FROM edges o INDEXED BY idx_edges_file
          WHERE o.file_id=s.file_id AND o.kind='calls' AND o.src_node_id=s.id
            AND (o.dst_node_id IS NULL OR o.dst_node_id<>t.id)
       )
     )
   )
   AND NOT EXISTS (SELECT 1 FROM edge_candidates a WHERE a.edge_id=e.id AND a.dst_node_id<>w.dst_node_id AND a.confidence>=0.4)
   AND NOT EXISTS (SELECT 1 FROM edges back INDEXED BY idx_edges_file
                     JOIN edge_candidates bw ON bw.edge_id=back.id AND bw.dst_node_id=back.dst_node_id
                    WHERE back.file_id=s.file_id AND back.kind='calls' AND back.src_node_id=t.id AND back.dst_node_id=s.id AND bw.confidence>=0.4)`,
			func(rows *sql.Rows) error {
				for rows.Next() {
					var srcID, srcName string
					var h conceptHit
					r := &h.result
					if err := rows.Scan(&srcID, &srcName, &r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path,
						&r.Line, &h.start, &h.end, &r.fileHash, &r.Signature, &r.form); err != nil {
						return err
					}
					if prev, ok := delegates[srcID]; ok {
						if prev.hit.result.NodeID != r.NodeID {
							prev.ambiguous = true
							delegates[srcID] = prev
						}
						continue
					}
					delegates[srcID] = replacement{srcName: srcName, hit: h}
				}
				return nil
			}, string(execData), wt)
	})
	if err != nil {
		return err
	}
	for _, pair := range ids {
		origID := pair[0]
		h := top[posByID[origID]]
		chosen, hasChosen := conceptHit{}, false
		execID := origID
		if rep, ok := bodies[origID]; ok {
			if rep.ambiguous {
				continue
			}
			chosen, hasChosen = rep.hit, true
			execID = rep.hit.result.NodeID
		}
		if del, ok := delegates[execID]; ok && !del.ambiguous {
			allowCrossName := del.hit.result.Name == h.result.Name || !slices.ContainsFunc(mentioned, func(m string) bool {
				return m == h.result.Name || m == h.result.QualifiedName
			})
			if allowCrossName {
				chosen, hasChosen = del.hit, true
			}
		}
		if !hasChosen {
			continue
		}
		chosen.result.Score = h.result.Score
		chosen.priority = h.priority
		chosen.location = h.location
		chosen.documentation = h.documentation
		*h = chosen
	}
	return nil
}

func dedupConceptNodeIDs(ranked []*conceptHit) []*conceptHit {
	seen := make(map[string]bool, len(ranked))
	out := ranked[:0]
	for _, h := range ranked {
		if h.result.NodeID != "" {
			if seen[h.result.NodeID] {
				continue
			}
			seen[h.result.NodeID] = true
		}
		out = append(out, h)
	}
	return out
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
