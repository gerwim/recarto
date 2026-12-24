package mcp

import (
	"context"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/memory"
)

// Only the leading ranked match in each repository can recruit history.
// A structural overview, named subjects and verified passages have their
// own evidence of relevance and can support more than one association.
func locationSubjects(matches []taskMatch) []taskMatch {
	if len(matches) < 2 || matches[0].source != rankedTask || hasOverview(matches) {
		return matches
	}
	var scope []taskMatch
	for _, m := range matches {
		if !slices.ContainsFunc(scope, func(s taskMatch) bool { return s.repo.rc == m.repo.rc }) {
			scope = append(scope, m)
		}
	}
	return scope
}

func taskMemories(ctx context.Context, a *app.App, rs []repoState, matches []taskMatch, in TaskContextInput, clues graph.TaskHints) ([]scopedResult, bool, error) {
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
			TaskHint: in.Task, Files: slices.Clone(clues.Files), Symbols: slices.Clone(clues.Names),
			Limit: taskMemoryLimit + 1, NoRefExpansion: true,
		}
		if in.Evidence != "" || len(clues.Files) > 0 || len(matches) > 0 || clues.ExcludeTests {
			q.Accept = taskRefFilter(rc, matches, clues)
		}
		if len(matches) > 0 {
			// A resolved name in another store must not authorize a local
			// note. Rebuild the structural query from scoped matches only.
			q.Files, q.Symbols = nil, nil
		}
		for _, m := range matches {
			if m.hit.NodeID == "" || rc != nil && m.repo.rc != rc {
				continue
			}
			if !slices.Contains(q.Files, m.hit.Path) {
				q.Files = append(q.Files, m.hit.Path)
			}
			if m.source == fileOutline {
				continue
			}
			for _, name := range clues.Names {
				if m.hit.MatchesName(name) && !slices.Contains(q.Symbols, name) {
					q.Symbols = append(q.Symbols, name)
				}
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

// A joint anchor must agree with one definition, never a file from
// one hit and a symbol from another. A single anchor must also agree
// with the selected scope, even after a strong text hit.
func taskRefFilter(rc *app.RepoContext, matches []taskMatch, clues graph.TaskHints) func(*memory.Record) bool {
	return func(record *memory.Record) bool {
		refs := record.Refs
		file := slices.ContainsFunc(refs, func(r memory.Ref) bool { return r.Type == memory.RefFile })
		symbol := slices.ContainsFunc(refs, func(r memory.Ref) bool { return r.Type == memory.RefSymbol })
		if clues.ExcludeTests && file && !slices.ContainsFunc(refs, func(r memory.Ref) bool {
			return r.Type == memory.RefFile && !graph.IsTestPath(r.Value)
		}) {
			return false
		}
		if !file && !symbol {
			return true
		}
		if file && len(clues.Files) != 0 && !slices.ContainsFunc(refs, func(r memory.Ref) bool {
			return r.Type == memory.RefFile && slices.Contains(clues.Files, r.Value)
		}) {
			return false
		}
		if len(matches) == 0 {
			// A historical name can outlive its index entry. A symbol
			// alone cannot establish that it was in a requested file.
			if len(clues.Files) > 0 && !file {
				return false
			}
			if symbol && (clues.Definition || clues.Direction != "") {
				return slices.ContainsFunc(refs, func(r memory.Ref) bool {
					return r.Type == memory.RefSymbol && slices.Contains(clues.Names, r.Value)
				})
			}
			return true
		}
		for _, m := range matches {
			if rc != nil && m.repo.rc != rc {
				continue
			}
			pathMatch, nameMatch := referenceMatch(refs, m.hit)
			if m.source == fileOutline {
				if pathMatch {
					return true
				}
				continue
			}
			if (!file || pathMatch) && (!symbol || nameMatch) {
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

func referenceMatch(refs []memory.Ref, h graph.SearchResult) (file, symbol bool) {
	for _, r := range refs {
		switch r.Type {
		case memory.RefFile:
			file = file || r.Value == h.Path
		case memory.RefSymbol:
			symbol = symbol || h.MatchesName(r.Value)
		}
	}
	return file, symbol
}

// Label a verified association when two pieces of code share the page.
// Don't invent a one-to-one pairing from a flat set of references.
func memorySubject(r scopedResult, scope []taskMatch) string {
	if len(scope) < 2 || r.Signals["structural"] == 0 {
		return ""
	}
	var name string
	refs := r.Record.Refs
	hasFile := slices.ContainsFunc(refs, func(ref memory.Ref) bool { return ref.Type == memory.RefFile })
	for _, m := range scope {
		if r.scope != scopeWorkspace && m.repo.rc.Engine != r.engine {
			continue
		}
		file, symbol := referenceMatch(refs, m.hit)
		if !symbol || hasFile && !file {
			continue
		}
		if name != "" {
			return ""
		}
		name = m.hit.QualifiedName
	}
	return name
}

func taskMemory(r scopedResult, request taskRequest) TaskMemory {
	record := r.Record
	task := request.in.Task
	item := TaskMemory{ID: record.ID, Kind: record.Kind, Repo: r.repo, Scope: r.scope, Caveat: r.Caveat(), Title: record.Title}
	if record.Kind == memory.KindBug {
		cause, _ := record.Extra["root_cause"].(string)
		fix, _ := record.Extra["fix"].(string)
		if request.cause && strings.TrimSpace(cause) != "" {
			item.RootCause = taskExcerpt(cause, task)
		}
		if strings.TrimSpace(fix) != "" && (item.RootCause == "" || request.fix) {
			item.Fix = taskExcerpt(fix, task)
		}
		if item.RootCause != "" || item.Fix != "" {
			return item
		}
		if strings.TrimSpace(cause) != "" {
			item.Excerpt = taskExcerpt(cause, task)
			return item
		}
	}
	if body := strings.TrimSpace(record.Body); body != record.Title {
		item.Excerpt = request.noteExcerpt(body)
	}
	return item
}

func (out *TaskContextOutput) addTaskMemory(r scopedResult, request taskRequest, scope []taskMatch, budget int, page memoryPage) {
	item := taskMemory(r, request)
	item.For = memorySubject(r, scope)
	out.displayMemory(r.engine, item, budget, page)
}

func (out *TaskContextOutput) displayMemory(engine *memory.Engine, item TaskMemory, budget int, page memoryPage) {
	if !appendWithin(&out.Memories, item, out, &out.BudgetUsed, budget) {
		out.Truncated = true
		item.Excerpt, item.Fix, item.RootCause = "", "", ""
		if item.Title == "" || !appendWithin(&out.Memories, item, out, &out.BudgetUsed, budget) {
			return
		}
	}
	page[engine] = append(page[engine], item.display())
}

func (item TaskMemory) display() memory.Display {
	field := memory.ShownTitle
	switch {
	case item.RootCause != "" && item.Fix != "":
		field = memory.ShownCauseAndFix
	case item.RootCause != "":
		field = memory.ShownCause
	case item.Fix != "":
		field = memory.ShownFix
	case item.Excerpt != "":
		field = memory.ShownExcerpt
	}
	body := strings.TrimSpace(item.RootCause + " " + item.Fix + " " + item.Excerpt)
	return memory.NewDisplay(item.ID, field, item.Title, body)
}
