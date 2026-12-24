package mcp

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

type taskMatch struct {
	repo      repoState
	hit       graph.SearchResult
	source    taskSource
	ambiguous bool
}

type taskSource uint8

const (
	rankedTask taskSource = iota
	namedTask
	hierarchyTask
	fileOutline
)

type taskParts [][]graph.SearchResult

// Use the most specific evidence available across all repositories.
// An explicit symbol takes priority, followed by a question scoped to
// named files, then a short outline if only the file matched.
func taskMatches(ctx context.Context, rs []repoState, in TaskContextInput, clues graph.TaskHints) ([]taskMatch, error) {
	task, files := in.Task, clues.Files
	anchors := make(taskParts, len(rs))
	scoped := len(files) > 0
	// An explicit single-word request may be a simple name such as
	// "Run" that would be too noisy to act on inside an automatic hook.
	if !in.Overview && len(clues.Names)+len(files) == 0 && strings.IndexFunc(task, unicode.IsSpace) < 0 {
		clues.Names = []string{task}
	}
	literals := clues.Names
	if len(literals)+len(files) > 0 {
		for i, s := range rs {
			if s.empty {
				continue
			}
			lookup := s.rc.Graph.TaskSymbols
			if in.Evidence != "" {
				lookup = s.rc.Graph.TaskSubjects
			}
			hits, err := lookup(ctx, s.rc.Git.Worktree, clues, taskSymbolLimit+1)
			if err != nil {
				return nil, err
			}
			// A file constraint applies even when the file is absent or
			// another worktree has an exact match for the requested name.
			if scoped {
				hits = slices.DeleteFunc(hits, func(hit graph.SearchResult) bool {
					return !slices.Contains(files, hit.Path)
				})
			}
			anchors[i] = hits
		}
		if clues.TypeQuestion() {
			return anchors.merge(rs, hierarchyTask), nil
		}
		if named := anchors.named(literals); named != nil {
			matches := named.merge(rs, namedTask)
			if clues.Definition {
				matches = slices.DeleteFunc(matches, func(m taskMatch) bool { return m.hit.Score < matches[0].hit.Score })
			}
			markAlternatives(matches, literals)
			return matches, nil
		}
	}

	if clues.Direction != "" || in.Evidence != "" && clues.Definition {
		// A similarly named definition would answer a different question.
		return nil, nil
	}
	ranked := make(taskParts, len(rs))
	found := false
	for i, s := range rs {
		if s.empty || (scoped && len(anchors[i]) == 0) {
			continue
		}
		var hits []graph.SearchResult
		var err error
		switch {
		case in.Overview:
			hits, err = s.rc.Graph.SearchOverview(ctx, s.rc.Git.Worktree, task, taskSymbolLimit+1)
		case scoped:
			hits, err = s.rc.Graph.SearchInFiles(ctx, s.rc.Git.Worktree, task, files, taskSymbolLimit+1)
		default:
			// No explicit name resolved. A word from a missing identifier
			// can still help match the question, but treating it as an
			// agent-supplied guess bypasses the normal evidence checks.
			hits, err = s.rc.Graph.Search(ctx, s.rc.Git.Worktree, task, "", "", taskSymbolLimit+1)
		}
		if err != nil {
			return nil, err
		}
		hits = clues.Filter(hits)
		ranked[i] = hits
		found = found || len(hits) > 0
	}
	if scoped && !found {
		return anchors.merge(rs, fileOutline), nil
	}
	return ranked.merge(rs, rankedTask), nil
}

// Keep requested names without treating a file outline as a definition.
func (parts taskParts) named(names []string) taskParts {
	var out taskParts
	for i, hits := range parts {
		for _, hit := range hits {
			if !slices.ContainsFunc(names, hit.MatchesName) {
				continue
			}
			if out == nil {
				out = make(taskParts, len(parts))
			}
			out[i] = append(out[i], hit)
		}
	}
	return out
}

// Interleave by rank since scores from different indexes are not comparable.
func (parts taskParts) merge(rs []repoState, source taskSource) []taskMatch {
	var out []taskMatch
	depth := 0
	for _, hits := range parts {
		depth = max(depth, len(hits))
	}
	for rank := range depth {
		for i, hits := range parts {
			if rank < len(hits) {
				out = append(out, taskMatch{repo: rs[i], hit: hits[rank], source: source})
			}
		}
	}
	if source == hierarchyTask {
		// Prefer a resolved edge over a matching external base name,
		// including when the two come from different repositories.
		slices.SortStableFunc(out, func(a, b taskMatch) int {
			if a.hit.NameOnly() == b.hit.NameOnly() {
				return 0
			}
			if a.hit.NameOnly() {
				return 1
			}
			return -1
		})
	}
	if source == namedTask {
		// Only literal scores (name, path or both) are comparable across repos.
		slices.SortStableFunc(out, func(a, b taskMatch) int {
			return cmp.Or(cmp.Compare(b.hit.Score, a.hit.Score), graph.ValueTier(a.hit)-graph.ValueTier(b.hit))
		})
	}
	return out
}

// Repeated spellings can mean overloads or different owners. Compare
// only equally preferred declarations of the same requested name. A task
// that asks about two different names does not make either one ambiguous.
func markAlternatives(matches []taskMatch, names []string) {
	for _, name := range names {
		var first *taskMatch
		for i := range matches {
			m := &matches[i]
			if !m.hit.MatchesName(name) {
				continue
			}
			if first == nil {
				first = m
				continue
			}
			if first.hit.Score == m.hit.Score && graph.ValueTier(first.hit) == graph.ValueTier(m.hit) {
				first.ambiguous = true
				m.ambiguous = true
			}
		}
	}
}

// A single code lookup can start while Git checks the current checkout.
// Literal, settings and multi-repository requests have separate search
// and freshness rules. They continue to resolve their scope first.
func (r taskRequest) prepareSearch(ctx context.Context, a *app.App, in TaskContextInput) ([]repoState, []taskMatch, bool, error) {
	if r.settings == nil && r.literal == "" {
		rc, served, err := graphTarget(a, in.Repo)
		if err != nil {
			return nil, nil, false, err
		}
		if !served && !rc.Git.NonGit && !app.SharedStore(rc.Git.RepoID) {
			s := repoState{rc: rc, built: true}
			if len(a.Repos) > 0 {
				s.label = repoLabel(a, rc)
			}
			var matches []taskMatch
			freshness, ok := rc.Graph.CheckAndSearch(ctx, rc.Git.Worktree, freshWait, func(lookup context.Context) error {
				var err error
				matches, err = taskMatches(lookup, []repoState{s}, in, r.clues)
				return err
			})
			if ok {
				return []repoState{s}, matches, true, nil
			}
			if ctx.Err() != nil {
				return nil, nil, false, ctx.Err()
			}
			state, err := stateOf(ctx, a, rc, false, func() graph.Freshness { return freshness })
			state.label = s.label
			return []repoState{state}, nil, false, err
		}
	}
	rs, err := r.contextRepos(ctx, a)
	return rs, nil, false, err
}
