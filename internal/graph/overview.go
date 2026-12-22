package graph

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/gerwim/recarto/internal/store"
)

// SearchOverview treats the agent's input as a topic, even when it
// looks like a literal identifier. Natural questions and explicit
// requests share candidate retrieval, ranking and document fallback.
func (e *Engine) SearchOverview(ctx context.Context, worktree, topic string, limit int) ([]SearchResult, error) {
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	q, ok := parseConcept(topic).overviewPlan(worktree, true)
	if !ok {
		return nil, nil
	}
	hits, err := e.overviewSearch(ctx, worktree, q, "", "", limit)
	if err != nil {
		return nil, err
	}
	_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
	return dedupBySymbol(hits, limit), nil
}

func (e *Engine) overviewSearch(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]SearchResult, error) {
	// Keep candidate selection, call sites and any test under one snapshot.
	var results []SearchResult
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		nodes, err := overviewCandidates(ctx, c, worktree, q.words, kind, lang)
		if err != nil || len(nodes) == 0 {
			return err
		}
		external, err := connectOverview(ctx, c, worktree, nodes)
		if err != nil {
			return err
		}
		callers, err := overviewCallers(ctx, c, worktree, external, kind, lang)
		if err != nil {
			return err
		}
		results = selectOverview(append(nodes, callers...), limit)
		return attachOverviewTest(ctx, c, worktree, results)
	})
	if err != nil {
		return nil, err
	}
	if len(results) == 0 {
		// The topic may be mentioned only in documentation.
		return e.conceptSearch(ctx, worktree, q, kind, lang, limit)
	}
	return results, nil
}

type overviewNode struct {
	result SearchResult
	key    string // logical symbol, shared by overloads
	match  topicMatch
	usedBy []string // paths of callers outside this file
	overviewLinks
}

func newOverviewNode(r SearchResult, match topicMatch) *overviewNode {
	return &overviewNode{result: r, key: symbolKey(r), match: match}
}

type overviewLinks struct {
	users   int            // distinct production callers
	calls   []overviewCall // resolved calls to other topic matches
	tests   int            // distinct test callers
	example *CallNode      // representative direct test
}

type overviewCall struct {
	target     string
	line       int
	confidence float64
}

// OverviewMatch identifies a member of a feature overview. The caller
// can pack those results together without reinterpreting the prompt.
func (r SearchResult) OverviewMatch() bool { return r.overview != nil }

// OverviewCallTo reports a resolved call between two results from an
// overview. Keep the site from the same read snapshot as the ranking.
func (r SearchResult) OverviewCallTo(other SearchResult) (line int, confidence string, ok bool) {
	if r.overview == nil || other.overview == nil {
		return 0, "", false
	}
	for _, site := range r.overview.calls {
		if site.target == other.NodeID {
			return site.line, confLabel(site.confidence), true
		}
	}
	return 0, "", false
}

// OverviewTest returns the first tested operation's representative
// example and how many distinct tests called it in the snapshot.
func (r SearchResult) OverviewTest() (CallNode, int) {
	if r.overview == nil || r.overview.example == nil {
		return CallNode{}, 0
	}
	return *r.overview.example, r.overview.tests
}

// Fetch one example only after ranking. Reuse the direct call lookup
// and its tie breaks without opening a new transaction per result.
func attachOverviewTest(ctx context.Context, c store.Conn, worktree string, results []SearchResult) error {
	for _, r := range results {
		if r.overview.tests == 0 || IsTypeKind(r.Kind) {
			continue
		}
		q := callQuery{worktree: worktree, direction: "callers", testsOnly: true, minConfidence: .4, limit: 1}
		tests, _, err := q.neighbors(ctx, c, []string{r.NodeID}, nil)
		if len(tests) > 0 {
			r.overview.example = &tests[0]
		}
		return err
	}
	return nil
}

// Count each distinct caller once. Ignore recursion, guesses and weaker
// alternatives. Keep the strongest site, breaking ties by source line.
func connectOverview(ctx context.Context, c store.Conn, worktree string, nodes []*overviewNode) (map[string][]overviewCall, error) {
	if len(nodes) == 0 {
		return nil, nil
	}
	index := make(map[string]*overviewNode, len(nodes))
	ids := make([]string, len(nodes))
	for i, n := range nodes {
		index[n.result.NodeID] = n
		ids[i] = n.result.NodeID
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	external := make(map[string][]overviewCall)
	// Probe the destination index for each candidate, even in a fresh
	// store without statistics. A scan of all edges can dwarf the search.
	err = store.ReadRows(ctx, c, `
SELECT t.key, e.src_node_id, s.is_test, f.path, e.line, w.confidence
  FROM json_each(?) t
 CROSS JOIN edges e ON e.dst_node_id = t.value AND e.kind = 'calls'
 CROSS JOIN edge_candidates w ON w.edge_id = e.id AND w.dst_node_id = e.dst_node_id
 CROSS JOIN nodes s ON s.id = e.src_node_id
 CROSS JOIN files f ON f.id = s.file_id AND f.worktree = ?
 WHERE e.src_node_id <> e.dst_node_id AND w.confidence >= 0.4
 ORDER BY t.key, e.src_node_id, w.confidence DESC, e.line`, func(rows *sql.Rows) error {
		prev := -1
		var lastCaller string
		for rows.Next() {
			var i int
			var caller, path string
			var test bool
			var site overviewCall
			if err := rows.Scan(&i, &caller, &test, &path, &site.line, &site.confidence); err != nil {
				return err
			}
			if prev == i && caller == lastCaller {
				continue
			}
			prev, lastCaller = i, caller
			n := nodes[i]
			if path != n.result.Path {
				n.usedBy = append(n.usedBy, path)
			}
			if test {
				n.tests++
				continue
			}
			n.users++
			site.target = n.result.NodeID
			if from := index[caller]; from != nil {
				from.calls = append(from.calls, site)
			} else if site.confidence >= 0.8 && n.match >= topicInScope && n.operation() {
				external[caller] = append(external[caller], site)
			}
		}
		return nil
	}, string(raw), worktree)
	return external, err
}
