package mcp

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"unicode"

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
	fileOutline
)

type taskParts [][]graph.SearchResult

// Use the most specific evidence available across all repositories.
// An explicit symbol takes priority, followed by a question scoped to
// named files, then a short outline if only the file matched.
func taskMatches(ctx context.Context, rs []repoState, task string, names, files []string) ([]taskMatch, error) {
	anchors := make(taskParts, len(rs))
	hasFile := false
	// An explicit single-word request may be a simple name such as
	// "Run" that would be too noisy to act on inside an automatic hook.
	literals := names
	if len(names)+len(files) == 0 && strings.IndexFunc(task, unicode.IsSpace) < 0 {
		literals = []string{task}
	}
	if len(literals)+len(files) > 0 {
		for i, s := range rs {
			if s.empty {
				continue
			}
			hits, err := s.rc.Graph.TaskSymbols(ctx, s.rc.Git.Worktree, literals, files, taskSymbolLimit+1)
			if err != nil {
				return nil, err
			}
			anchors[i] = hits
			hasFile = hasFile || len(hits) > 0
		}
		if named := anchors.named(literals, files); named != nil {
			matches := named.merge(rs, namedTask)
			markAlternatives(matches, literals)
			return matches, nil
		}
	}

	ranked := make(taskParts, len(rs))
	found := false
	for i, s := range rs {
		if s.empty || (hasFile && len(anchors[i]) == 0) {
			continue
		}
		var hits []graph.SearchResult
		var err error
		if hasFile {
			hits, err = s.rc.Graph.SearchInFiles(ctx, s.rc.Git.Worktree, task, files, taskSymbolLimit+1)
		} else {
			hits, err = s.rc.Graph.SearchGuided(ctx, s.rc.Git.Worktree, task, names, "", "", taskSymbolLimit+1)
		}
		if err != nil {
			return nil, err
		}
		ranked[i] = hits
		found = found || len(hits) > 0
	}
	if hasFile && !found {
		return anchors.merge(rs, fileOutline), nil
	}
	return ranked.merge(rs, rankedTask), nil
}

// Keep all requested names but drop incidental neighbours. If the task
// identifies the file containing a name, definitions of that same name
// in other files cannot be the requested target.
func (parts taskParts) named(names, files []string) taskParts {
	if len(names) == 0 {
		return nil
	}
	scoped := make(map[string]bool)
	for _, hits := range parts {
		for _, hit := range hits {
			if !slices.Contains(files, hit.Path) {
				continue
			}
			for _, name := range names {
				if hit.MatchesName(name) {
					scoped[name] = true
				}
			}
		}
	}
	var out taskParts
	for i, hits := range parts {
		for _, hit := range hits {
			keep := slices.ContainsFunc(names, func(name string) bool {
				return hit.MatchesName(name) && (!scoped[name] || slices.Contains(files, hit.Path))
			})
			if !keep {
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
	for rank := 0; rank <= taskSymbolLimit; rank++ {
		for i, hits := range parts {
			if rank < len(hits) {
				out = append(out, taskMatch{repo: rs[i], hit: hits[rank], source: source})
			}
		}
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
