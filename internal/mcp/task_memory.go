package mcp

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/memory"
)

func taskMemories(ctx context.Context, a *app.App, rs []repoState, matches []taskMatch, task string, names, files []string) ([]scopedResult, bool, error) {
	if !a.Features.On(features.MemoryTools) {
		return nil, false, nil
	}
	var repos []*app.RepoContext
	for _, s := range rs {
		repos = append(repos, s.rc)
	}
	ranked, partial, err := rankedIn(ctx, a, repos, func(rc *app.RepoContext) memory.RecallQuery {
		// A graph hit can identify a stored reference. Adding its terms
		// to the actual question can also make unrelated notes look relevant.
		q := memory.RecallQuery{
			TaskHint: task, Files: slices.Clone(files), Symbols: slices.Clone(names),
			Limit: taskMemoryLimit + 1, NoRefExpansion: true,
			AcceptRefs: taskRefFilter(rc, matches),
		}
		for _, m := range matches {
			if m.source == fileOutline || m.hit.NodeID == "" || rc != nil && m.repo.rc != rc {
				continue
			}
			if !slices.Contains(q.Files, m.hit.Path) {
				q.Files = append(q.Files, m.hit.Path)
			}
			for _, name := range []string{m.hit.Name, m.hit.QualifiedName} {
				if name != "" && !slices.Contains(q.Symbols, name) {
					q.Symbols = append(q.Symbols, name)
				}
			}
		}
		return q
	})
	return focusTaskMemories(ranked), partial, err
}

// If a task identifies a definition, a note with both file and symbol
// anchors must agree with the same definition in this store. Notes with
// only one kind of anchor still apply at their recorded scope.
func taskRefFilter(rc *app.RepoContext, matches []taskMatch) func([]memory.Ref) bool {
	if len(matches) == 0 || matches[0].source != namedTask {
		return nil
	}
	return func(refs []memory.Ref) bool {
		file := slices.ContainsFunc(refs, func(r memory.Ref) bool { return r.Type == memory.RefFile })
		symbol := slices.ContainsFunc(refs, func(r memory.Ref) bool { return r.Type == memory.RefSymbol })
		if !file || !symbol {
			return true
		}
		for _, m := range matches {
			if rc != nil && m.repo.rc != rc {
				continue
			}
			var pathMatch, nameMatch bool
			for _, r := range refs {
				switch r.Type {
				case memory.RefFile:
					pathMatch = pathMatch || r.Value == m.hit.Path
				case memory.RefSymbol:
					nameMatch = nameMatch || m.hit.MatchesName(r.Value)
				}
			}
			if pathMatch && nameMatch {
				return true
			}
		}
		return false
	}
}

// Keep anchors and the closest textual matches. General pins are already
// in the session. Use the actual match signals before confidence, recency
// and trust adjustments so those priors cannot turn a near miss into a hit.
func focusTaskMemories(ranked []scopedResult) []scopedResult {
	text := func(r scopedResult) float64 { return r.Signals["lexical"] + r.Signals["semantic"] }
	var best float64
	for _, r := range ranked {
		best = max(best, text(r))
	}
	return slices.DeleteFunc(ranked, func(r scopedResult) bool {
		return r.Signals["structural"] == 0 && (text(r) == 0 || text(r) < .8*best)
	})
}

func taskMemory(r scopedResult, task string) TaskMemory {
	record := r.Record
	item := TaskMemory{ID: record.ID, Kind: record.Kind, Repo: r.repo, Scope: r.scope, Caveat: r.Caveat(), Title: record.Title}
	// The error is already in the title. Surface the recorded fix directly
	// instead of repeating the error in an excerpt that looks incomplete.
	if fix, ok := record.Extra["fix"].(string); record.Kind == memory.KindBug && ok && strings.TrimSpace(fix) != "" {
		item.Fix = taskExcerpt(fix, task)
	} else if cause, _ := record.Extra["root_cause"].(string); record.Kind == memory.KindBug && strings.TrimSpace(cause) != "" {
		item.Excerpt = taskExcerpt(cause, task)
	} else if body := strings.TrimSpace(record.Body); body != record.Title {
		item.Excerpt = taskExcerpt(body, task)
	}
	return item
}

func (out *TaskContextOutput) addTaskMemory(r scopedResult, task string, budget int) (scopedResult, bool) {
	item := taskMemory(r, task)
	if !appendWithin(&out.Memories, item, out, &out.BudgetUsed, budget) {
		out.Truncated = true
		item.Excerpt, item.Fix = "", ""
		if item.Title == "" || !appendWithin(&out.Memories, item, out, &out.BudgetUsed, budget) {
			return scopedResult{}, false
		}
	}
	record := *r.Record
	record.Body = cmp.Or(item.Fix, item.Excerpt)
	r.Record = &record
	return r, true
}
