package mcp

import (
	"context"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/retrieval"
)

// A short, named entry point can spend the first hop on a wrapper.
// Follow at most one more unambiguous operation on the requested detail.
// Keep the original answer unless all three sources and both edges fit.
func (v *passageView) continueCall(ctx context.Context, a *app.App, out *TaskContextOutput, chosen []retrieval.Passage, budget int) []retrieval.Passage {
	pool := &v.pool
	if len(chosen) != 2 || len(pool.sources) != 2 || chosen[0].Index != 0 || chosen[1].Index != 1 || pool.partial ||
		pool.sources[0].Origin != retrieval.Subject || pool.sources[1].Origin != retrieval.Callee || len(pool.sources[1].FromLead) != 1 {
		return chosen
	}
	entry, caller := pool.sources[0].Definition, pool.sources[1]
	first, ok := caller.CallFrom(chosen[0])
	if !ok || len(entry.Statements) > 2 || len(entry.Text) > 512 || len(caller.Definition.Statements) == 0 {
		return chosen
	}
	remaining := graph.MaxEvidenceBytes - pool.spent
	if remaining <= 0 {
		return chosen
	}
	ctx, cancel := context.WithTimeout(ctx, 75*time.Millisecond)
	defer cancel()
	middle := pool.matches[1]
	rc := middle.repo.rc
	wt := rc.Git.Worktree
	sites, more, err := rc.Graph.CalleeSites(ctx, wt, middle.hit, 64)
	if err != nil || more {
		return chosen
	}
	next, ok := v.query.Follow(caller.Definition, chosen[1], sites)
	h := next.Target
	if !ok || h.QualifiedName == "" || h.Ref() == "" || h.IsTest() || graph.IsTypeKind(h.Kind) {
		return chosen
	}
	for _, m := range pool.matches {
		if h.NodeID == m.hit.NodeID || h.QualifiedName == m.hit.QualifiedName {
			return chosen
		}
	}
	defs, _, err := rc.Graph.ReadEvidence(ctx, wt, []graph.SearchResult{h}, remaining)
	if err != nil || defs[h.Ref()].Text == "" {
		return chosen
	}
	match := taskMatch{repo: middle.repo, hit: h}
	rows, partial := taskLocations(ctx, a, []taskMatch{match})
	if ctx.Err() != nil {
		return chosen
	}

	candidate := retrieval.Candidate{Name: h.Name, Definition: defs[h.Ref()], Origin: retrieval.Callee}
	planned := *out
	planned.Calls = []TaskCall{passageCall(v.symbols[0], v.symbols[1], first), passageCall(v.symbols[1], rows[0], next.Site)}
	capacity := planned.passageCapacity(budget) - v.cost(chosen[0])
	price := func(p retrieval.Passage) int { return passageCost(passageRow(rows[0], h, p)) }
	for _, body := range []retrieval.Passage{chosen[1], next.Focus} {
		tail := v.policy.selectPassages(v.query, []retrieval.Candidate{candidate}, capacity-v.cost(body), price)
		if len(tail) == 0 {
			continue
		}
		v.symbols = append(v.symbols, rows[0])
		pool.matches = append(pool.matches, match)
		pool.sources = append(pool.sources, candidate)
		tail[0].Index = 2
		out.Calls = planned.Calls
		out.Truncated = out.Truncated || partial
		return []retrieval.Passage{chosen[0], body, tail[0]}
	}
	return chosen
}
