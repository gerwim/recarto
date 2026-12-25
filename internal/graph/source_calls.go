package graph

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/gerwim/recarto/internal/store"
)

// CalleeSite represents a single source expression. The targets are
// alternatives, including when several carry the same qualified name.
type CalleeSite struct {
	Line, StartByte int
	Targets         []CalleeTarget
}

type CalleeTarget struct {
	Definition SearchResult
	Confidence string
}

// CalleeSites collects one outgoing step for automatic source retrieval.
// Group by expression before charging the site limit. The regular trace
// tool remains available for deeper or more speculative exploration.
func (e *Engine) CalleeSites(ctx context.Context, worktree string, anchor SearchResult, limit int) ([]CalleeSite, bool, error) {
	if anchor.Ref() == "" || limit <= 0 {
		return nil, false, nil
	}
	var sites []CalleeSite
	var more bool
	err := e.st.ReadTx(ctx, func(db store.Conn) error {
		roots, _, err := definitionRows(ctx, db, worktree, anchor.Path, anchor.Ref(), 1)
		if err != nil {
			return err
		}
		if len(roots) != 1 || roots[0].fileHash != anchor.fileHash {
			more = true
			return nil
		}
		sites, more, err = boundedSites(ctx, db, worktree, anchor.NodeID)
		return err
	})
	if err != nil {
		return nil, false, err
	}
	slices.SortStableFunc(sites, func(a, b CalleeSite) int {
		return cmp.Or(cmp.Compare(a.Line, b.Line), cmp.Compare(a.StartByte, b.StartByte))
	})
	return sites[:min(limit, len(sites))], more || len(sites) > limit, nil
}

// Bound the edge set before resolving targets. LIMIT without ORDER BY
// can select an arbitrary prefix. If either cap is exceeded, no site
// from that prefix can safely supply a unique target for automatic use.
func boundedSites(ctx context.Context, db store.Conn, worktree, id string) ([]CalleeSite, bool, error) {
	const maxEdges = 64
	const maxRows = 128
	var count int
	err := db.QueryRowContext(ctx, `SELECT count(*) FROM (
		SELECT 1 FROM edges WHERE src_node_id=? AND kind='calls' LIMIT ?)`, id, maxEdges+1).Scan(&count)
	if err != nil || count == 0 || count > maxEdges {
		return nil, count > maxEdges, err
	}
	const query = `
SELECT ed.id, ed.line, ed.start_byte, ec.confidence, n.id, n.name, n.qualified_name,
       n.kind, f.language, f.path, n.start_line, f.content_hash, n.is_test, n.signature
  FROM (SELECT id, line, start_byte FROM edges
         WHERE src_node_id = ? AND kind = 'calls' LIMIT ?) AS ed
  CROSS JOIN edge_candidates ec ON ec.edge_id = ed.id
  CROSS JOIN nodes n ON n.id = ec.dst_node_id
  CROSS JOIN files f ON f.id = n.file_id
 WHERE f.worktree = ? LIMIT ?`
	// Group by edge ID without relying on the database's join order.
	sites := make([]CalleeSite, 0, count)
	index := make(map[string]int, count)
	overflow := false
	err = store.ReadRows(ctx, db, query, func(rows *sql.Rows) error {
		n := 0
		for rows.Next() {
			var edge string
			var line, start int
			var confidence float64
			var r SearchResult
			if err := rows.Scan(&edge, &line, &start, &confidence, &r.NodeID, &r.Name, &r.QualifiedName,
				&r.Kind, &r.Language, &r.Path, &r.Line, &r.fileHash, &r.isTest, &r.Signature); err != nil {
				return err
			}
			n++
			if n > maxRows {
				overflow = true
				return nil
			}
			if confidence < .4 {
				continue
			}
			i, ok := index[edge]
			if !ok {
				i = len(sites)
				index[edge] = i
				sites = append(sites, CalleeSite{Line: line, StartByte: start})
			}
			sites[i].Targets = append(sites[i].Targets, CalleeTarget{Definition: r, Confidence: confLabel(confidence)})
		}
		return rows.Err()
	}, id, maxEdges, worktree, maxRows+1)
	if err != nil || overflow {
		return nil, overflow, err
	}
	return sites, false, nil
}
