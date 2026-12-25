package mcp

import (
	"context"

	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/retrieval"
)

// An ambiguous request stays ambiguous. Keep the original refs,
// narrowing instructions and memory scope. Only add source if every
// visible operation can be represented, with no guesses about calls.
func (r taskRequest) explainAlternatives(ctx context.Context, out *TaskContextOutput, matches []taskMatch, budget int) ([]graph.SnippetUsage, error) {
	if len(matches) < 2 || len(out.Notes) == 0 || !r.completeNamedPage(matches, out.Symbols) {
		return nil, nil
	}
	for _, m := range matches {
		if graph.IsTypeKind(m.hit.Kind) {
			member, err := r.addTypeMember(ctx, out, matches, budget, 0)
			return []graph.SnippetUsage{member}, err
		}
	}
	for i, m := range matches {
		s := out.Symbols[i]
		if !m.ambiguous || graph.ValueTier(m.hit) != 0 || s.Snippet != "" || s.Ref == "" {
			return nil, nil
		}
		switch m.hit.Kind {
		case "function", "method", "constructor":
		default:
			return nil, nil
		}
		// An excerpt cited by line must distinguish the alternatives.
		for _, prev := range out.Symbols[:i] {
			if s.Path == prev.Path && s.Line == prev.Line {
				return nil, nil
			}
		}
	}
	q := retrieval.Interpret(r.code, r.clues.Names)
	if q.Residual() == "" {
		return nil, nil
	}
	pool := passageSeeds(matches)
	if err := pool.read(ctx); err != nil || pool.partial {
		return nil, err
	}

	row := func(p retrieval.Passage) TaskSymbol {
		s := passageRow(out.Symbols[p.Index], matches[p.Index].hit, p)
		if !p.Excerpt {
			s.Signature = "" // already present in the complete definition
		}
		return s
	}
	chosen := retrieval.CompareDefinitions(q, pool.sources, out.passageCapacity(budget), func(p retrieval.Passage) int {
		return passageCost(row(p))
	})
	var usage []graph.SnippetUsage
	for _, p := range chosen {
		out.Symbols[p.Index] = row(p)
		if !p.Excerpt {
			usage = append(usage, pool.sources[p.Index].Definition.Usage(p.Text))
		}
	}
	for _, p := range chosen {
		out.includeInput(p.Index, q.WithInput(p, pool.sources[p.Index].Definition), budget, false)
	}
	return usage, nil
}
