package mcp

import (
	"context"
	"fmt"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

type AnalyzeImpactInput struct {
	Symbol      string `json:"symbol" jsonschema:"name or ref"`
	Depth       int    `json:"depth,omitempty" jsonschema:"1-4 hops (default 2)"`
	TokenBudget int    `json:"token_budget,omitempty"`
	Repo        string `json:"repo,omitempty"`
}

type ImpactUse struct {
	Symbol     string `json:"symbol,omitempty"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Depth      int    `json:"depth"`
	Via        string `json:"via,omitempty"`
	Kind       string `json:"kind"`
	Method     string `json:"method,omitempty"`
	Confidence string `json:"confidence"`
}

type AnalyzeImpactOutput struct {
	Found      bool               `json:"found"`
	Repo       string             `json:"repo,omitempty"`
	Repos      []string           `json:"repos,omitempty"`
	Target     string             `json:"target,omitempty"`
	Overloads  int                `json:"overloads,omitempty"`
	Candidates []SnippetCandidate `json:"candidates,omitempty"`
	Uses       []ImpactUse        `json:"uses,omitempty"`
	Tests      []ImpactUse        `json:"tests,omitempty"`
	Notes      []string           `json:"notes,omitempty"`
	Truncated  bool               `json:"truncated"`
	BudgetUsed int                `json:"budget_used"`
}

func impactUse(site graph.ImpactSite) ImpactUse {
	return ImpactUse{
		Symbol: site.Symbol, Path: site.Path, Line: site.Line, Depth: site.Depth, Via: site.Via,
		Kind: site.Kind, Method: site.Method, Confidence: site.Confidence,
	}
}

// AnalyzeImpact is shared by the standalone CLI and MCP. Disambiguation uses
// the same selectors and versioned references as get_code_snippet.
func AnalyzeImpact(ctx context.Context, a *app.App, in AnalyzeImpactInput) (AnalyzeImpactOutput, error) {
	var out AnalyzeImpactOutput
	budget, err := tokenBudget(in.TokenBudget, 800)
	if err != nil {
		return out, err
	}
	if in.Depth == 0 {
		in.Depth = 2
	}
	if in.Depth < 1 || in.Depth > graph.MaxImpactDepth || strings.TrimSpace(in.Symbol) == "" {
		return out, fmt.Errorf("pass a symbol and a depth of 1 to %d", graph.MaxImpactDepth)
	}
	rs, err := contextRepos(ctx, a, in.Repo)
	if err != nil {
		return out, err
	}
	out.Notes = contextNotes(rs)
	owner := &rs[0]
	if len(rs) > 1 {
		settled, err := settleSnippet(ctx, rs, false, nil, in.Symbol)
		if err != nil {
			return out, err
		}
		owner = settled.owner
		if len(settled.repos) > 0 {
			out.Notes = append(out.Notes, "Select a repo.")
			out.Repos = repoNames(settled.repos)
		}
	}
	if owner != nil && !owner.empty {
		out.Repo = owner.label
		result, err := owner.rc.Graph.Impact(ctx, owner.rc.Git.Worktree, "", in.Symbol, in.Depth)
		if err != nil {
			return out, err
		}
		out.Truncated = result.Truncated
		for _, c := range result.Candidates {
			if !appendWithin(&out.Candidates, candidate(c), &out, &out.BudgetUsed, budget) {
				out.Truncated = true
				break
			}
		}
		if len(result.Roots) > 0 {
			out.Found = true
			out.Target = result.Roots[0].QualifiedName
			if len(result.Roots) > 1 {
				out.Overloads = len(result.Roots)
			}
			if len(result.Uses)+len(result.Tests) == 0 {
				out.Notes = append(out.Notes, "No indexed uses. Check find_references for text or dynamic dispatch.")
			}
			// Interleave the two groups for admission, keeping shortest paths
			// first within each so a long caller list leaves room for tests.
			for i := 0; i < max(len(result.Uses), len(result.Tests)); i++ {
				added := false
				if i < len(result.Uses) {
					added = appendWithin(&out.Uses, impactUse(result.Uses[i]), &out, &out.BudgetUsed, budget)
				}
				if i < len(result.Tests) {
					added = appendWithin(&out.Tests, impactUse(result.Tests[i]), &out, &out.BudgetUsed, budget) || added
				}
				if !added {
					break
				}
			}
			out.Truncated = out.Truncated || len(out.Uses) < len(result.Uses) || len(out.Tests) < len(result.Tests)
		}
	}
	if measureBudget(&out, &out.BudgetUsed) > budget {
		return AnalyzeImpactOutput{}, fmt.Errorf("raise token_budget to fit impact metadata")
	}
	return out, nil
}
