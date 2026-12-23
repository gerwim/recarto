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
	request := parseConcept(topic)
	// A full question may have no single structural subject. Searching
	// for every word (including "how" and "does") loses the useful terms.
	if request.explain && len(request.overviewTerms(worktree)) == 0 {
		return e.Search(ctx, worktree, topic, "", "", limit)
	}
	q, ok := request.overviewPlan(worktree, true)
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
		callers, err := overviewCallers(ctx, c, worktree, external, kind, lang, overviewWindow)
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
	resultLinks
}

func newOverviewNode(r SearchResult, match topicMatch) *overviewNode {
	return &overviewNode{result: r, key: symbolKey(r), match: match}
}

// All links in a page belong to the same search and index snapshot.
// Never combine query coverage or edges from independent searches.
type resultGroup struct {
	behaviorWords []string // normalized terms for a process question, empty for an overview
}

type resultLinks struct {
	group            *resultGroup
	name, scope, doc topicWords     // terms directly supported by the declaration and its comment
	users            int            // distinct production callers
	calls            []overviewCall // resolved calls to other topic matches
	tests            int            // distinct test callers
	example          *CallNode      // representative direct test
}

const maxMatchedSites = 8

// One edge per caller and target contributes to ranking, regardless
// of how many branches invoke the same operation.
type overviewCall struct {
	target          string
	line, startByte int
	confidence      float64
	additional      []MatchedCall
}

func (c *overviewCall) primary() MatchedCall {
	return MatchedCall{Line: c.line, StartByte: c.startByte, Confidence: confLabel(c.confidence)}
}

// OverviewMatch identifies a member of a feature overview. The caller
// can pack those results together without reinterpreting the prompt.
func (r SearchResult) OverviewMatch() bool { return r.links != nil && !r.BehaviorMatch() }

// BehaviorMatch identifies a ranked operation or rule from a question
// about a process. These results can supply source passages as well.
func (r SearchResult) BehaviorMatch() bool {
	return r.links != nil && r.links.group != nil && len(r.links.group.behaviorWords) != 0
}

// MatchedCall retains an unambiguous site from the ranking snapshot.
// StartByte is absolute, so a client can check an excerpt byte for byte.
type MatchedCall struct {
	Line, StartByte int
	Confidence      string
}

func (r SearchResult) callTo(other SearchResult) *overviewCall {
	if r.links == nil || r.links.group == nil || other.links == nil || r.links.group != other.links.group {
		return nil
	}
	for i := range r.links.calls {
		if c := &r.links.calls[i]; c.target == other.NodeID {
			return c
		}
	}
	return nil
}

// CallTo reports the strongest resolved site in a single search snapshot.
func (r SearchResult) CallTo(other SearchResult) (MatchedCall, bool) {
	if c := r.callTo(other); c != nil {
		return c.primary(), true
	}
	return MatchedCall{}, false
}

// CallSitesTo also includes later sites so an excerpt can show a call
// even when the representative site is in a different branch.
func (r SearchResult) CallSitesTo(other SearchResult) []MatchedCall {
	c := r.callTo(other)
	if c == nil {
		return nil
	}
	sites := make([]MatchedCall, 1, len(c.additional)+1)
	sites[0] = c.primary()
	return append(sites, c.additional...)
}

// OverviewTest returns the first tested operation's representative
// example and how many distinct tests called it in the snapshot.
func (r SearchResult) OverviewTest() (CallNode, int) {
	if r.links == nil || r.links.example == nil {
		return CallNode{}, 0
	}
	return *r.links.example, r.links.tests
}

// Fetch one example only after ranking. Reuse the direct call lookup
// and its tie breaks without opening a new transaction per result.
func attachOverviewTest(ctx context.Context, c store.Conn, worktree string, results []SearchResult) error {
	for _, r := range results {
		if r.links.tests == 0 || IsTypeKind(r.Kind) {
			continue
		}
		q := callQuery{worktree: worktree, direction: "callers", testsOnly: true, minConfidence: .4, limit: 1}
		tests, _, err := q.neighbors(ctx, c, []string{r.NodeID}, nil)
		if len(tests) > 0 {
			r.links.example = &tests[0]
		}
		return err
	}
	return nil
}

// Count each distinct caller once. Ignore recursion, guesses and weaker
// alternatives. Exclude ambiguous sites even when only one target made
// the page. Break ties between equally strong sites by source position.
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
SELECT t.key, e.src_node_id, s.is_test, f.path, e.line, e.start_byte, w.confidence
  FROM json_each(?) t
 CROSS JOIN edges e ON e.dst_node_id = t.value AND e.kind = 'calls'
 CROSS JOIN edge_candidates w ON w.edge_id = e.id AND w.dst_node_id = e.dst_node_id
 CROSS JOIN nodes s ON s.id = e.src_node_id
 CROSS JOIN files f ON f.id = s.file_id AND f.worktree = ?
 WHERE e.src_node_id <> e.dst_node_id AND w.confidence >= 0.4
   AND NOT EXISTS (SELECT 1 FROM edge_candidates a WHERE a.edge_id = e.id
                   AND a.dst_node_id <> w.dst_node_id AND a.confidence >= 0.4)
 ORDER BY t.key, e.src_node_id, w.confidence DESC, e.line, e.start_byte`, func(rows *sql.Rows) error {
		prev := -1
		var lastCaller string
		var pair *overviewCall
		for rows.Next() {
			var i int
			var caller, path string
			var test bool
			var site overviewCall
			if err := rows.Scan(&i, &caller, &test, &path, &site.line, &site.startByte, &site.confidence); err != nil {
				return err
			}
			if prev == i && caller == lastCaller {
				if pair != nil && len(pair.additional) < maxMatchedSites-1 {
					pair.additional = append(pair.additional, site.primary())
				}
				continue
			}
			prev, lastCaller, pair = i, caller, nil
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
				pair = &from.calls[len(from.calls)-1]
			} else if site.confidence >= 0.8 && n.match >= topicInScope && n.operation() {
				links := append(external[caller], site)
				external[caller] = links
				pair = &links[len(links)-1]
			}
		}
		return nil
	}, string(raw), worktree)
	return external, err
}
