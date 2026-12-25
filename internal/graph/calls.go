package graph

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

type callQuery struct {
	testsOnly, excludeTests bool
	worktree, direction     string
	minConfidence           float64
	limit                   int
}

// Keep the table constrained by the input IDs first. Without CROSS JOIN a
// fresh store with no statistics may scan the worktree once per hop.
func (q callQuery) statement(n int) string {
	const columns = `
SELECT ed.id, ed.line, n.id, n.name, n.qualified_name, f.path, n.start_line,
       n.is_test, ec.confidence, ec.method, ed.dst_recv`
	// A site can propose several targets. Even when looking backwards from
	// just one target, a stronger binding elsewhere rules out its weak guesses.
	const filter = ` AND f.worktree = ? AND ec.confidence >= ?
   AND (ec.confidence >= 0.4 OR NOT EXISTS (
          SELECT 1 FROM edge_candidates better
           WHERE better.edge_id = ec.edge_id AND better.confidence >= 0.4
       ))`
	// Visit the strongest binding first, then stable source positions.
	// An early dynamic call must never mask a typed call to the same node.
	ph := strings.Repeat("?,", n-1) + "?"
	if q.direction == "callers" {
		testFilter := ""
		if q.testsOnly {
			testFilter = " AND n.is_test = 1"
		}
		return columns + `
  FROM edge_candidates ec
  CROSS JOIN edges ed ON ed.id = ec.edge_id
  CROSS JOIN nodes n  ON n.id = ed.src_node_id
  CROSS JOIN files f  ON f.id = n.file_id
 WHERE ed.kind='calls' AND ec.dst_node_id IN (` + ph + `)` + filter + testFilter + `
 ORDER BY ec.confidence DESC, n.is_test, f.path, ed.line, ed.start_byte, ed.dst_name, ec.method, n.start_byte`
	}
	return columns + `
  FROM edges ed
  CROSS JOIN files ef ON ef.id = ed.file_id
  CROSS JOIN edge_candidates ec ON ec.edge_id = ed.id
  CROSS JOIN nodes n ON n.id = ec.dst_node_id
  CROSS JOIN files f ON f.id = n.file_id
 WHERE ed.kind='calls' AND ed.src_node_id IN (` + ph + `)` + filter + `
 ORDER BY ec.confidence DESC, ef.path, ed.line, ed.start_byte, ed.dst_name, f.path, n.start_byte, n.qualified_name`
}

// neighbors keeps one strongest occurrence per definition. Only admitted
// neighbors occupy space, even for thousands of repeated calls. Skip cycles
// before counting against either the per-site limit or the overall fanout.
func (q callQuery) neighbors(ctx context.Context, db store.Conn, ids []string, visited map[string]bool) ([]CallNode, bool, error) {
	const lowCapPerEdge = 5
	if len(ids) == 0 {
		return nil, false, nil
	}
	args := make([]any, 0, len(ids)+2)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, q.worktree, q.minConfidence)
	var nodes []CallNode
	more := false
	err := store.ReadRows(ctx, db, q.statement(len(ids)), func(rows *sql.Rows) error {
		seen := map[string]bool{}
		weak := map[string]int{}
		var edge, recv string
		var conf float64
		var n CallNode
		for rows.Next() {
			if err := rows.Scan(&edge, &n.CallLine, &n.NodeID, &n.Name, &n.QualifiedName, &n.Path, &n.Line,
				&n.IsTest, &conf, &n.Resolution, &recv); err != nil {
				return err
			}
			if q.excludeTests && (n.IsTest || isTestPath(n.Path)) {
				continue
			}
			if visited[n.NodeID] || seen[n.NodeID] {
				continue
			}
			n.Confidence = confLabel(conf)
			if n.Confidence == "low" {
				if weak[edge] >= lowCapPerEdge {
					more = true
					continue
				}
				weak[edge]++
			}
			if len(nodes) == q.limit {
				more = true
				break
			}
			seen[n.NodeID] = true
			n.Receiver = compactReceiver(recv)
			nodes = append(nodes, n)
		}
		return nil
	}, args...)
	return nodes, more, err
}

// DirectCalls answers an explicit task question about an exact definition.
// Restrict the single hop to medium or stronger bindings. For a test question,
// apply the test filter before the limit even on very widely used methods.
func (e *Engine) DirectCalls(ctx context.Context, worktree string, hit SearchResult, hints TaskHints, limit int) ([]CallNode, bool, error) {
	if hit.Ref() == "" || (hints.Direction != "callers" && hints.Direction != "callees") || limit <= 0 {
		return nil, false, fmt.Errorf("direct calls need a definition, direction and positive limit")
	}
	q := callQuery{worktree: worktree, direction: hints.Direction, testsOnly: hints.WantsTests, excludeTests: hints.ExcludeTests, minConfidence: .4, limit: limit}
	var nodes []CallNode
	var more bool
	err := e.st.ReadTx(ctx, func(db store.Conn) error {
		roots, _, err := definitionRows(ctx, db, worktree, hit.Path, hit.Ref(), 1)
		if err != nil {
			return err
		}
		if len(roots) == 0 {
			return fmt.Errorf("graph: stale definition, search again")
		}
		nodes, more, err = q.neighbors(ctx, db, []string{hit.NodeID}, nil)
		return err
	})
	return nodes, more, err
}
