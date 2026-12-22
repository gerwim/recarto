package graph

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/gerwim/recarto/internal/store"
)

// ImpactSite is one representative use in an enclosing symbol (or file).
// Depth counts edges back to the requested definition. Confidence is the
// weakest link on that path, not a probability that the code will break.
type ImpactSite struct {
	Symbol, Path             string
	Line, Depth              int
	Kind, Method, Confidence string
	Via                      string
}

// ImpactResult keeps test callers separate so production fan-out cannot
// consume the entire display budget. Candidates means the root was ambiguous.
type ImpactResult struct {
	Roots, Candidates []SnippetCandidate
	Uses, Tests       []ImpactSite
	Truncated         bool
}

const (
	MaxImpactDepth = 4
	impactRowLimit = 256 // distinct callers per hop, independently for tests and production
)

// Impact follows indexed inbound calls and references in one read snapshot.
// It never guesses an owner for an ambiguous symbol or scans the worktree.
func (e *Engine) Impact(ctx context.Context, worktree, path, symbol string, depth int) (ImpactResult, error) {
	if depth < 1 || depth > MaxImpactDepth {
		return ImpactResult{}, fmt.Errorf("depth must be between 1 and %d", MaxImpactDepth)
	}
	var out ImpactResult
	err := e.st.ReadTx(ctx, func(db store.Conn) error {
		roots, more, err := definitions(ctx, db, worktree, path, symbol)
		if err != nil || len(roots) == 0 {
			return err
		}
		if more || (len(roots) > 1 && !isOverloadSet(roots)) {
			out.Candidates, out.Truncated = roots, more
			return nil
		}
		out.Roots = roots
		frontier := map[string]float64{}
		for _, root := range roots {
			frontier[root.id] = 1
		}
		if IsTypeKind(roots[0].Kind) {
			more, err := addMembers(ctx, db, worktree, roots[0], frontier)
			if err != nil {
				return err
			}
			out.Truncated = more
		}
		walk := impactWalk{best: map[string]float64{}}
		for id := range frontier {
			walk.best[id] = 1
		}
		for hop := 1; hop <= depth && len(frontier) > 0; hop++ {
			frontier, err = walk.expand(ctx, db, worktree, frontier, hop)
			if err != nil {
				return err
			}
		}
		walk.collect(&out)
		return nil
	})
	return out, err
}

// Include calls to the declared members of a type. Rust impl blocks are
// separate nodes, sometimes in other files in the same worktree.
func addMembers(ctx context.Context, db store.Conn, worktree string, root SnippetCandidate, frontier map[string]float64) (bool, error) {
	rows, err := db.QueryContext(ctx, `
SELECT m.id FROM nodes parent
  JOIN edges ed ON ed.src_node_id = parent.id AND ed.kind = 'contains'
  JOIN nodes m ON m.id = ed.dst_node_id
  JOIN files f ON f.id = m.file_id
 WHERE (parent.id = ? OR (parent.kind = 'impl' AND parent.qualified_name = ?))
   AND f.worktree = ? AND m.kind IN ('method','function','constructor','property')
 ORDER BY f.path, m.start_byte, m.qualified_name LIMIT ?`, root.id, root.QualifiedName, worktree, impactRowLimit+1)
	if err != nil {
		return false, err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		if len(frontier) > impactRowLimit {
			return true, nil
		}
		frontier[id] = 1
	}
	return false, rows.Err()
}

// Drive both joins from the bounded frontier through the destination
// indexes. A callable may have multiple candidate targets. Non-call edges
// have a single indexed target and no resolver confidence, so treat them
// conservatively. Never follow a containment edge back up to its parent.
//
// Resolve each frontier name once. Collapse identical edges to the first
// line before looking up caller names. Apply limits after deduplication
// and test classification in Go, since a raw edge limit would allow a
// single caller to hide all other uses.
const impactSQL = `
WITH frontier AS MATERIALIZED (
 SELECT j.key AS id, j.value AS strength, n.qualified_name AS via
   FROM json_each(?) j
   CROSS JOIN nodes n ON n.id = j.key
),
uses AS (
 SELECT ed.src_node_id AS src, ed.file_id, ed.line, ed.kind, ec.method,
        min(fr.strength, ec.confidence) AS strength, fr.via AS via
   FROM frontier fr
   CROSS JOIN edge_candidates ec ON ec.dst_node_id = fr.id
   CROSS JOIN edges ed ON ed.id = ec.edge_id
  WHERE ed.kind = 'calls'
 UNION ALL
 SELECT ed.src_node_id, ed.file_id, ed.line, ed.kind, '', min(fr.strength, 0.5), fr.via
   FROM frontier fr
   CROSS JOIN edges ed ON ed.dst_node_id = fr.id
  WHERE ed.kind NOT IN ('calls', 'contains')
), grouped AS (
 SELECT src, file_id, min(line) AS line, kind, method, strength, via
   FROM uses
  GROUP BY src, file_id, kind, method, strength, via
)
SELECT coalesce(u.src,''), coalesce(n.qualified_name,''), f.path, u.line,
       u.kind, u.method, u.strength, u.via, coalesce(n.is_test,0)
  FROM grouped u
  CROSS JOIN files f ON f.id = u.file_id
  LEFT JOIN nodes n ON n.id = u.src
 WHERE f.worktree = ?
 ORDER BY u.strength DESC, f.path, u.line, n.start_byte, n.qualified_name, u.kind, u.via, u.method`

// Keep a stronger path even if a shorter, less certain one reached the
// caller first. Ties stay with the shortest path and then source order.
type impactVisit struct {
	key      string
	strength float64
	site     ImpactSite
	test     bool
}

type impactWalk struct {
	best      map[string]float64
	visits    []impactVisit
	truncated bool
}

func (w *impactWalk) collect(out *ImpactResult) {
	out.Truncated = out.Truncated || w.truncated
	for _, v := range w.visits {
		if w.best[v.key] != v.strength {
			continue
		}
		if v.site.Via == out.Roots[0].QualifiedName {
			v.site.Via = ""
		}
		if v.test {
			out.Tests = append(out.Tests, v.site)
		} else {
			out.Uses = append(out.Uses, v.site)
		}
	}
}

func (w *impactWalk) expand(ctx context.Context, db store.Conn, worktree string, frontier map[string]float64, hop int) (map[string]float64, error) {
	ids, err := json.Marshal(frontier)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, impactSQL, string(ids), worktree)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	next := map[string]float64{}
	var tests, uses int
	for rows.Next() {
		var v impactVisit
		s := &v.site
		var src string
		if err := rows.Scan(&src, &s.Symbol, &s.Path, &s.Line, &s.Kind, &s.Method, &v.strength, &s.Via, &v.test); err != nil {
			return nil, err
		}
		v.key = src
		if src == "" {
			v.key = "file:" + s.Path
			v.test = isTestPath(s.Path)
		}
		// The strongest use at this depth comes first. A strictly
		// stronger path at a later hop may need to expand this node again.
		if strongest, seen := w.best[v.key]; seen && v.strength <= strongest {
			continue
		}
		if v.test && tests == impactRowLimit || !v.test && uses == impactRowLimit {
			w.truncated = true
			if tests == impactRowLimit && uses == impactRowLimit {
				break
			}
			continue
		}
		if v.test {
			tests++
		} else {
			uses++
		}
		w.best[v.key] = v.strength
		s.Depth, s.Confidence = hop, confLabel(v.strength)
		w.visits = append(w.visits, v)
		// A weak name collision does not justify expanding unrelated callers.
		if src != "" && v.strength >= .4 {
			next[src] = v.strength
		}
	}
	return next, rows.Err()
}
