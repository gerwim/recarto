package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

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
	impactRowLimit = 256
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
		seen := map[string]bool{}
		for id := range frontier {
			seen[id] = true
		}
		for hop := 1; hop <= depth && len(frontier) > 0; hop++ {
			frontier, err = out.expand(ctx, db, worktree, frontier, seen, hop)
			if err != nil {
				return err
			}
		}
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
const impactSQL = `
WITH frontier AS (SELECT key AS id, value AS strength FROM json_each(?)),
uses AS (
 SELECT ed.src_node_id AS src, ed.file_id, ed.line, ed.kind, ec.method,
        min(fr.strength, ec.confidence) AS strength, fr.id AS dst
   FROM frontier fr
   CROSS JOIN edge_candidates ec ON ec.dst_node_id = fr.id
   CROSS JOIN edges ed ON ed.id = ec.edge_id
  WHERE ed.kind = 'calls'
 UNION ALL
 SELECT ed.src_node_id, ed.file_id, ed.line, ed.kind, '', min(fr.strength, 0.5), fr.id
   FROM frontier fr
   CROSS JOIN edges ed ON ed.dst_node_id = fr.id
  WHERE ed.kind NOT IN ('calls', 'contains')
)
SELECT coalesce(u.src,''), coalesce(n.qualified_name,''), f.path, u.line,
       u.kind, u.method, u.strength, target.qualified_name
  FROM uses u
  CROSS JOIN files f ON f.id = u.file_id
  CROSS JOIN nodes target ON target.id = u.dst
  LEFT JOIN nodes n ON n.id = u.src
 WHERE f.worktree = ?
 ORDER BY u.strength DESC, f.path, u.line, n.start_byte, u.kind, target.qualified_name, u.method
 LIMIT ?`

func (out *ImpactResult) expand(ctx context.Context, db store.Conn, worktree string, frontier map[string]float64, seen map[string]bool, hop int) (map[string]float64, error) {
	ids, err := json.Marshal(frontier)
	if err != nil {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, impactSQL, string(ids), worktree, impactRowLimit+1)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	next := map[string]float64{}
	for i := 0; rows.Next(); i++ {
		if i == impactRowLimit {
			out.Truncated = true
			break
		}
		var site ImpactSite
		var src string
		var strength float64
		if err := rows.Scan(&src, &site.Symbol, &site.Path, &site.Line, &site.Kind, &site.Method, &strength, &site.Via); err != nil {
			return nil, err
		}
		key := src
		if src == "" {
			key = "file:" + site.Path
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		site.Depth, site.Confidence = hop, confLabel(strength)
		if site.Via == out.Roots[0].QualifiedName {
			site.Via = ""
		}
		if isTestPath(site.Path) || (strings.HasSuffix(site.Path, ".rs") && strings.Contains("."+site.Symbol, ".tests.")) {
			out.Tests = append(out.Tests, site)
		} else {
			out.Uses = append(out.Uses, site)
		}
		// Expanding a weak name collision produces many unrelated callers.
		if src != "" && strength >= 0.4 {
			next[src] = strength
		}
	}
	return next, rows.Err()
}
