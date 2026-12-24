package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/secretfilter"
)

// Suggested spellings are optional lookups. Keep them out of the task
// text, all ranking decisions, and the set of memory and test subjects.
func taskCandidates(input []string) ([]string, error) {
	if len(input) > 8 {
		return nil, fmt.Errorf("provide at most 8 candidate_symbols")
	}
	var names []string
	for _, s := range input {
		if len(s) > 256 || secretfilter.CheckText("candidate_symbols", s) != nil {
			return nil, fmt.Errorf("provide candidate_symbols of at most 256 bytes without credentials")
		}
		name := strings.TrimSuffix(strings.TrimSpace(s), "()")
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names, nil
}

// Only offer one unambiguous production definition in the selected repos.
// A name that is missing, overloaded, or present in two repositories
// cannot establish which definition the agent meant.
func (r taskRequest) suggestion(ctx context.Context, repos []repoState, matches []taskMatch) (*TaskSymbol, error) {
	names := r.in.CandidateSymbols
	if len(names) == 0 || r.in.Overview || r.history || r.settings != nil || !r.clues.AllowsSuggestions(r.code) ||
		len(matches) > 0 && matches[0].source != rankedTask {
		return nil, nil
	}
	var candidates []taskMatch
	for _, s := range repos {
		if s.unfinished() || s.stale() {
			return nil, nil
		}
		if s.empty {
			continue
		}
		hits, err := s.rc.Graph.TaskCandidates(ctx, s.rc.Git.Worktree, r.code, names)
		if err != nil {
			return nil, err
		}
		for _, hit := range hits {
			candidates = append(candidates, taskMatch{repo: s, hit: hit})
		}
	}
	var best taskMatch
	for _, name := range names {
		var match *taskMatch
		for i, m := range candidates {
			if !m.hit.MatchesName(name) {
				continue
			}
			if match != nil {
				match = nil
				break
			}
			match = &candidates[i]
		}
		if match != nil && match.hit.Score > best.hit.Score {
			best = *match
		}
	}
	if best.hit.Score == 0 {
		return nil, nil
	}
	hit := best.hit
	return &TaskSymbol{Repo: best.repo.label, Symbol: hit.QualifiedName, Path: hit.Path, Line: hit.Line, Kind: hit.Kind, Match: "candidate"}, nil
}

// Append only after independently selected evidence has been budgeted.
// The candidate can provide a next lookup, never replace an answer.
func (r taskRequest) addSuggestion(out *TaskContextOutput, budget int) {
	if r.candidate == nil {
		return
	}
	c := *r.candidate
	for _, s := range out.Symbols {
		if c.Repo == s.Repo && c.Path == s.Path && c.Line == s.Line && c.Symbol == s.Symbol {
			return
		}
	}
	out.addTaskSymbol(c, budget)
}
