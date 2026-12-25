package mcp

import (
	"context"
	"errors"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/configsearch"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/graph"
)

// Queries answered exclusively by live configuration have no graph
// dependency. Preserve repo selection while avoiding git status and a
// potentially expensive first index. Tentative requests can still need
// symbol search, and reader or test questions use the graph directly.
func (r taskRequest) contextRepos(ctx context.Context, a *app.App) ([]repoState, error) {
	q := r.settings
	if q == nil || !q.Required || q.Tests || q.Readers || r.cause || r.history {
		return contextRepos(ctx, a, r.in.Repo)
	}
	targets := a.Repos
	if r.in.Repo != "" || !a.CodelessWithRepos() {
		rc, err := repoTarget(a, r.in.Repo)
		if err != nil {
			return nil, err
		}
		targets = []*app.RepoContext{rc}
	}
	repos := make([]repoState, len(targets))
	for i, rc := range targets {
		repos[i].rc = rc
		if len(a.Repos) > 0 {
			repos[i].label = repoLabel(a, rc)
		}
	}
	return repos, nil
}

// A verified setting answers a value question directly. A tentative
// interpretation that found nothing leaves ordinary code search intact.
func (r taskRequest) settingContext(ctx context.Context, a *app.App, repos []repoState, out TaskContextOutput, budget int) (TaskContextOutput, bool, error) {
	// A basename also covers nested modules. Their discovery can take
	// longer than reading even the largest eligible manifest.
	scan, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
	defer cancel()
	found := false
	visible := make(map[*app.RepoContext][]configsearch.Match)
	for _, repo := range repos {
		rows, partial, err := repo.rc.Graph.Settings(scan, repo.rc.Git.Worktree, *r.settings, r.clues.ExcludeTests)
		if ctx.Err() != nil {
			return TaskContextOutput{}, true, ctx.Err()
		}
		var listErr *graph.ListError
		if err != nil && scan.Err() == nil && !errors.As(err, &listErr) {
			return TaskContextOutput{}, true, err
		}
		out.Truncated = out.Truncated || partial || err != nil
		for _, row := range rows {
			found = true
			item := ContentMatch{Repo: repo.label, Path: row.Path, Line: row.Line, Kind: "setting", Scope: row.Scope, Text: row.Text}
			if !appendWithin(&out.Matches, item, &out, &out.BudgetUsed, budget) {
				out.Truncated = true
				break
			}
			visible[repo.rc] = append(visible[repo.rc], row)
		}
	}
	if !found && !r.settings.Required {
		return TaskContextOutput{}, false, nil
	}
	if !found || out.Truncated {
		hint := r.tools.coreHint("No verified setting. Try search_content.", "No verified setting. Check the files.")
		if out.Truncated {
			hint = r.tools.coreHint("Partial settings. Use search_content for a wider search.", "Partial settings. Search the files.")
		}
		if !appendWithin(&out.Notes, hint, &out, &out.BudgetUsed, budget) {
			out.Truncated = true
		}
	}
	if len(visible) > 0 && (r.settings.Tests || r.settings.Readers) {
		if err := r.settingReferences(ctx, repos, visible, &out, budget); err != nil {
			return TaskContextOutput{}, true, err
		}
	}
	delivered := memoryPage{}
	if (r.cause || r.history) && len(visible) > 0 && a.Features.On(features.MemoryTools) {
		if err := r.settingDecisions(ctx, a, repos, visible, &out, budget, delivered); err != nil {
			return TaskContextOutput{}, true, err
		}
	}
	result, err := out.finish(ctx, budget, delivered)
	return result, true, err
}

func (r taskRequest) settingReferences(ctx context.Context, repos []repoState, visible map[*app.RepoContext][]configsearch.Match, out *TaskContextOutput, budget int) error {
	scan, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	for _, repo := range repos {
		rows, err := repo.rc.Graph.SettingReferences(scan, repo.rc.Git.Worktree, visible[repo.rc], r.settings.Tests && !r.clues.ExcludeTests, r.settings.Readers)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			var listErr *graph.ListError
			if scan.Err() == nil && !errors.As(err, &listErr) {
				return err
			}
			out.Truncated = true
			continue
		}
		for _, row := range rows {
			item := ContentMatch{Repo: repo.label, Path: row.Path, Line: row.Line, Kind: "reference", Symbol: row.Symbol, Text: row.Text}
			if row.IsTest() {
				item.Kind = "test_reference"
			}
			if !appendWithin(&out.Matches, item, out, &out.BudgetUsed, budget) {
				out.Truncated = true
				return nil
			}
		}
	}
	return nil
}
