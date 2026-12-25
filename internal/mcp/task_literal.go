package mcp

import (
	"context"
	"errors"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

// A literal proves a line exists. It doesn't establish that a definition
// calls another one, or that its recorded history explains this diagnostic.
func (r taskRequest) literalContext(ctx context.Context, a *app.App, repos []repoState, out TaskContextOutput, budget int) (TaskContextOutput, error) {
	var hint string
	if len(repos) != 1 {
		hint = r.tools.coreHint("Select a repo or use search_content for all repositories.", "Select a repo or search the files.")
		out.Truncated = true
	} else if repos[0].fresh.State != graph.Fresh {
		out.Truncated = true
		hint = r.tools.coreHint("Index incomplete. Try search_content.", "Index incomplete. Search the files.")
	} else {
		repo := repos[0]
		scan, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		hits, partial, err := repo.rc.Graph.LiteralEvidence(scan, repo.rc.Git.Worktree, r.literal, r.clues.Files)
		expired := scan.Err() != nil
		cancel()
		if ctx.Err() != nil {
			return TaskContextOutput{}, ctx.Err()
		}
		var listErr *graph.ListError
		if err != nil && !expired && !errors.As(err, &listErr) {
			return TaskContextOutput{}, err
		}
		out.Truncated = partial || err != nil
		for _, h := range hits {
			if r.clues.ExcludeTests && h.IsTest() {
				continue
			}
			row := ContentMatch{Repo: repo.label, Path: h.Path, Line: h.Line, Text: h.Text, Symbol: h.Symbol, Kind: h.Kind}
			if !appendWithin(&out.Matches, row, &out, &out.BudgetUsed, budget) {
				out.Truncated = true
				break
			}
		}
		switch {
		case out.Truncated:
			hint = r.tools.coreHint("Partial result. Use search_content for a wider search.", "Partial result. Search the files.")
		case len(out.Matches) == 0:
			hint = r.tools.coreHint("No exact line in indexed scope. Try search_content.", "No exact line in indexed scope. Search the files.")
		}
	}
	if hint != "" && !appendWithin(&out.Notes, hint, &out, &out.BudgetUsed, budget) {
		out.Truncated = true
	}
	// Search history with the original wording and explicit scope. A
	// coincidental string in a test shouldn't promote its file's notes.
	notes, partial, err := r.taskMemories(ctx, a, repos, nil)
	if err != nil {
		return TaskContextOutput{}, err
	}
	out.Truncated = out.Truncated || partial || len(notes) > taskMemoryLimit
	delivered := memoryPage{}
	for _, note := range notes[:min(len(notes), taskMemoryLimit)] {
		out.addTaskMemory(note, r, nil, budget, delivered)
	}
	return out.finish(ctx, budget, delivered)
}
