package mcp

import (
	"context"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/terms"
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

func (request taskRequest) taskMemories(ctx context.Context, a *app.App, rs []repoState, matches []taskMatch) ([]scopedResult, bool, error) {
	if !a.Features.On(features.MemoryTools) {
		return nil, false, nil
	}
	in, clues := request.in, request.clues
	var repos []*app.RepoContext
	for _, s := range rs {
		repos = append(repos, s.rc)
	}
	ranked, partial, err := rankedIn(ctx, a, repos, func(rc *app.RepoContext) memory.RecallQuery {
		// A graph hit can identify a stored reference. Adding its terms
		// to the actual question can also make unrelated notes look relevant.
		// Score the full contextual shortlist before focusTaskMemories
		// drops weak unanchored matches; dangling-ref demotion can rank a
		// strong stale-anchor note behind several marginal unanchored hits.
		const taskCandidateLimit = 24
		q := memory.RecallQuery{
			TaskHint: in.Task, Files: slices.Clone(clues.Files), Symbols: slices.Clone(clues.Names),
			Limit: taskCandidateLimit, NoRefExpansion: true,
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
	if len(ranked) == 0 || request.history || request.literal != "" {
		return focusTaskMemories(ranked), partial, err
	}
	question := terms.Focus(in.Task)
	ranked = focusTaskQuestion(ranked, question)
	// Narrow only incidental text matches whose full contents fit in
	// the preview. Keep explicit references and structured evidence.
	ranked = slices.DeleteFunc(ranked, func(r scopedResult) bool {
		m := r.Record
		return !m.Pinned && m.Kind != memory.KindBug && r.Signals["structural"] == 0 &&
			len(m.Body) <= previewBytes && r.engine.MissingDetail(question, m.Title+" "+m.Body)
	})
	return ranked, partial, err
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

// A strong subject match can crowd out a second note answering a
// different part of the question. Consider only the next result, in
// the same store, when the usual filter kept the first result alone.
func focusTaskQuestion(ranked []scopedResult, question string) []scopedResult {
	if len(ranked) < 2 {
		return focusTaskMemories(ranked)
	}
	a, b := ranked[0], ranked[1]
	focused := focusTaskMemories(ranked)
	if len(focused) != 1 || focused[0].Record != a.Record || a.engine != b.engine || a.scope != b.scope || a.repo != b.repo {
		return focused
	}
	for _, r := range []scopedResult{a, b} {
		m := r.Record
		if m.Pinned || m.Kind == memory.KindBug || len(m.Body) > previewBytes || r.Signals["structural"] > 0 ||
			m.Branch != "" && r.Signals["branch"] == 0 || r.Caveat() != "" {
			return focused
		}
	}
	if b.Signals["semantic"] >= .30 && taskTextScore(b) >= .5*taskTextScore(a) &&
		a.engine.AddsDetail(question, a.Record.Title+"\n"+a.Record.Body, b.Record.Title+"\n"+b.Record.Body) {
		return append(focused, b)
	}
	return focused
}

func taskTextScore(r scopedResult) float64 { return r.Signals["lexical"] + r.Signals["semantic"] }

// Keep anchors and the closest textual matches. General pins are already
// in the session. Use the actual match signals before confidence, recency
// and trust adjustments so those priors cannot turn a near miss into a hit.
func focusTaskMemories(ranked []scopedResult) []scopedResult {
	var best float64
	for _, r := range ranked {
		best = max(best, taskTextScore(r))
	}
	return slices.DeleteFunc(ranked, func(r scopedResult) bool {
		return r.Signals["structural"] == 0 && (taskTextScore(r) == 0 || taskTextScore(r) < .8*best)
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
	item := TaskMemory{ID: record.ID, Kind: record.Kind, Repo: r.repo, Scope: r.scope, Title: record.Title}
	item.Caveat = r.CaveatWithRating(request.tools == AllTools)
	// Unlike full memory views the compact task page omits branch names.
	// Keep cross-branch history useful without implying it is current.
	if same, known := r.Signals["branch"]; known && same == 0 && record.Branch != "" && item.Caveat == "" {
		item.Caveat = "Recorded on a different branch. Check current code."
	}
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
