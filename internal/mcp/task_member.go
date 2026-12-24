package mcp

import (
	"context"
	"strings"
	"time"

	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/retrieval"
)

// Extra source cannot select an owner, widen memory scope or displace a
// requested definition. Require a single spelling and the complete list
// of alternatives, with the original references still visible.
func (r taskRequest) completeNamedPage(matches []taskMatch, shown []TaskSymbol) bool {
	c := r.clues
	if len(c.Names) != 1 || len(c.Files) != 0 || c.Direction != "" || c.Definition ||
		c.TypeQuestion() || c.WantsTests || r.history || r.in.Overview {
		return false
	}
	if len(matches) == 0 || len(matches) >= taskSymbolLimit || len(matches) != len(shown) {
		return false
	}
	repo := matches[0].repo
	if repo.fresh.State != graph.Fresh {
		return false
	}
	for i, m := range matches {
		s := shown[i]
		if m.source != namedTask || m.repo.rc != repo.rc || !m.hit.MatchesName(c.Names[0]) ||
			s.Symbol != m.hit.QualifiedName || s.Path != m.hit.Path || s.Line != m.hit.Line {
			return false
		}
		if graph.ValueTier(m.hit) != 0 {
			continue
		}
		if s.Snippet == "" && (s.Ref == "" || s.Ref != m.hit.Ref()) {
			return false
		}
	}
	return true
}

func (r taskRequest) memberOwners(matches []taskMatch, shown []TaskSymbol) []graph.SearchResult {
	if !r.completeNamedPage(matches, shown) {
		return nil
	}
	var types []graph.SearchResult
	for _, m := range matches {
		if graph.ValueTier(m.hit) == 0 && graph.IsTypeKind(m.hit.Kind) {
			types = append(types, m.hit)
		}
	}
	return types
}

func (r taskRequest) addTypeMember(ctx context.Context, out *TaskContextOutput, matches []taskMatch, budget, spent int) (graph.SnippetUsage, error) {
	var none graph.SnippetUsage
	types := r.memberOwners(matches, out.Symbols)
	if len(types) == 0 {
		return none, nil
	}
	// A member fills the gap left by an oversized type. Drop that
	// fallback notice only if the new row actually fits.
	planned := *out
	if n := len(out.Notes); n > 0 && out.Notes[n-1] == r.tools.oversizeNote() {
		planned.Notes = planned.Notes[:n-1]
	}
	capacity := planned.passageCapacity(budget)
	for _, s := range out.Symbols {
		capacity -= passageCost(s)
	}
	q := retrieval.Interpret(r.code, r.clues.Names)
	if capacity <= 0 || q.Residual() == "" {
		return none, nil
	}

	repo := matches[0].repo
	scan, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	rc := repo.rc
	query := graph.WithoutSubjects(r.code, r.clues.Names)
	hit, def, err := rc.Graph.TypeMember(scan, rc.Git.Worktree, types, query, graph.MaxEvidenceBytes-spent)
	if err != nil || scan.Err() != nil || hit.Ref() == "" {
		return none, ctx.Err()
	}
	// A small class may already include the entire method. Detached
	// receiver methods can still add evidence after a full declaration.
	for _, s := range out.Symbols {
		if s.Snippet != "" && s.Path == hit.Path && s.Line <= hit.Line && hit.Line <= s.Line+strings.Count(s.Snippet, "\n") {
			return none, nil
		}
	}
	row := taskLocation(repo, hit)
	member := retrieval.Candidate{Origin: retrieval.Subject, Name: hit.Name, QualifiedName: hit.QualifiedName, Definition: def}
	chosen := retrieval.Select(q, []retrieval.Candidate{member}, capacity, func(p retrieval.Passage) int {
		return passageCost(passageRow(row, hit, p))
	})
	if len(chosen) == 0 || !appendWithin(&planned.Symbols, passageRow(row, hit, chosen[0]), &planned, &planned.BudgetUsed, budget) {
		return none, nil
	}
	*out = planned
	if chosen[0].Excerpt {
		out.Truncated = true
		return none, nil
	}
	return def.Usage(chosen[0].Text), nil
}
