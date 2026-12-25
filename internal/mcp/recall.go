package mcp

import (
	"context"
	"slices"
	"sort"
	"strings"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/terms"
)

type scopedResult struct {
	memory.RecallResult
	engine      *memory.Engine
	scope, repo string
}

func (r scopedResult) pin() bool {
	return r.Record.Kind == memory.KindDoNotRepeat && r.Record.Pinned
}

func (r scopedResult) view() MemoryView {
	return r.viewFor(AllTools)
}

func (r scopedResult) viewFor(tools Catalogue) MemoryView {
	v := viewOf(r.Record)
	v.Score, v.Caveat, v.MatchedOn = roundScore(r.Score), r.CaveatWithRating(tools == AllTools), r.MatchedOn()
	v.Scope, v.Repo = r.scope, r.repo
	return v
}

// rankedIn reads candidates without stamping them. Each store has its own
// branch and worktree. An explicitly scoped query only visits that repo and
// the optional shared workspace.
func rankedIn(ctx context.Context, a *app.App, repos []*app.RepoContext, query func(*app.RepoContext) memory.RecallQuery) ([]scopedResult, bool, error) {
	var merged []scopedResult
	partial := false
	add := func(eng *memory.Engine, rq memory.RecallQuery, scope, label string) error {
		rs, err := eng.Ranked(ctx, rq)
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.Record.Kind == memory.KindTodo && !a.Features.On(features.Todos) {
				continue
			}
			merged = append(merged, scopedResult{RecallResult: r, engine: eng, scope: scope, repo: label})
		}
		return nil
	}
	for _, rc := range repos {
		rq := query(rc)
		rq.Branch, rq.Worktree = rc.Git.CurrentBranch(ctx), rc.Git.Worktree
		label := ""
		if rc.Engine != a.Engine {
			label = repoLabel(a, rc)
		}
		if err := add(rc.Engine, rq, "", label); err != nil {
			if rc.Engine == a.Engine || len(repos) == 1 {
				return nil, false, err
			}
			partial = true
		}
	}
	if a.Workspace != nil {
		q := query(nil)
		q.Branch, q.Worktree = "", ""
		if err := add(a.Workspace.Engine, q, scopeWorkspace, ""); err != nil {
			partial = true
		}
	}
	sort.SliceStable(merged, func(i, j int) bool {
		if merged[i].pin() != merged[j].pin() {
			return merged[i].pin()
		}
		return merged[i].Score > merged[j].Score
	})
	return merged, partial, nil
}

// Keep each displayed field with its originating store until the page fits.
type memoryPage map[*memory.Engine][]memory.Display

func (page memoryPage) account(ctx context.Context, channel memory.DisplayChannel) {
	for eng, displays := range page {
		_ = eng.NoteDisplayed(ctx, channel, displays)
	}
}

func recallMemory(ctx context.Context, a *app.App, in RecallMemoryInput) (RecallMemoryOutput, error) {
	return AllTools.recallMemory(ctx, a, in)
}

func (tools Catalogue) recallMemory(ctx context.Context, a *app.App, in RecallMemoryInput) (RecallMemoryOutput, error) {
	budget, err := tokenBudget(in.TokenBudget, memory.DefaultRecallBudget)
	if err != nil {
		return RecallMemoryOutput{}, err
	}
	// Rank a pool so a large candidate need not crowd out a smaller match.
	merged, partial, err := rankedIn(ctx, a, a.AllRepos(), func(*app.RepoContext) memory.RecallQuery {
		return memory.RecallQuery{
			TaskHint: in.TaskHint, Files: in.Files, Symbols: in.Symbols,
			Kind: memory.Kind(in.Kind), MinScore: in.MinScore, Limit: max(50, in.Limit),
		}
	})
	if err != nil {
		return RecallMemoryOutput{}, err
	}
	if in.TaskHint != "" && len(in.Files) == 0 && len(in.Symbols) == 0 && in.Kind == "" && in.MinScore == 0 {
		history, _, _ := hintFocus(in.TaskHint)
		question := terms.Focus(in.TaskHint)
		if !history && strings.HasSuffix(question, "?") {
			var pins, candidates []scopedResult
			for _, r := range merged {
				if r.pin() {
					pins = append(pins, r)
				} else {
					candidates = append(candidates, r)
				}
			}
			hadMatch := slices.ContainsFunc(candidates, func(r scopedResult) bool {
				return r.Signals["structural"] > 0 || taskTextScore(r) > 0
			})
			candidates = focusTaskQuestion(candidates, question)
			candidates = slices.DeleteFunc(candidates, func(r scopedResult) bool {
				m := r.Record
				return !m.Pinned && m.Kind != memory.KindBug && r.Signals["structural"] == 0 &&
					len(m.Body) <= previewBytes && r.engine.MissingDetail(question, m.Title+" "+m.Body)
			})
			if hadMatch && len(candidates) == 0 && !slices.ContainsFunc(pins, func(r scopedResult) bool {
				return r.Signals["structural"] > 0 || taskTextScore(r) > 0
			}) {
				merged = nil
			} else {
				merged = append(pins, candidates...)
			}
		}
	}
	hasUnpinned := slices.ContainsFunc(merged, func(r scopedResult) bool { return !r.pin() })
	const minOverflowExcerptBytes = 96
	out := RecallMemoryOutput{Memories: []MemoryView{}, Truncated: partial}
	delivered := memoryPage{}
	for _, r := range merged {
		if in.Limit > 0 && out.Count >= in.Limit {
			out.Truncated = true
			break
		}
		// Reserve at least half the response for task-specific matches
		// after the highest priority pinned guardrail.
		cap := budget
		unmatchedPin := r.pin() && hasUnpinned && r.Signals["structural"] == 0 && taskTextScore(r) == 0
		if r.pin() && (out.Count > 0 || unmatchedPin) {
			cap /= 2
		}
		v := r.viewFor(tools)
		out.Memories = append(out.Memories, v)
		out.Count++
		idx := out.Count - 1
		maxBytes := ledger.ByteLimit(cap)
		if len(v.Body) > maxBytes || measureBudget(&out, &out.BudgetUsed) > cap {
			out.Truncated = true
			out.Memories[idx].BodyTruncated = true
			fitted := ""
			if out.Count == 1 {
				fitted = fitMemory(v.Body, in.TaskHint, maxBytes, func(prefix string) bool {
					out.Memories[0].Body = prefix
					return measureBudget(&out, &out.BudgetUsed) <= cap
				})
				if fitted == "" && unmatchedPin {
					maxBytes = ledger.ByteLimit(budget)
					fitted = fitMemory(v.Body, in.TaskHint, maxBytes, func(prefix string) bool {
						out.Memories[0].Body = prefix
						return measureBudget(&out, &out.BudgetUsed) <= budget
					})
				}
			} else if !r.pin() && len(v.Body) > previewBytes {
				excerptCap := min(maxBytes, previewBytes+len(excerptMarker))
				cand := fitMemory(v.Body, in.TaskHint, excerptCap, func(prefix string) bool {
					out.Memories[idx].Body = prefix
					return measureBudget(&out, &out.BudgetUsed) <= cap
				})
				if len(cand) >= minOverflowExcerptBytes {
					fitted = cand
				}
			}
			if fitted == "" {
				out.Count--
				out.Memories = out.Memories[:out.Count]
				continue
			}
			out.Memories[idx].Body = fitted
		}
		shown := out.Memories[out.Count-1]
		field := memory.ShownBody
		if shown.BodyTruncated {
			field = memory.ShownExcerpt
		}
		delivered[r.engine] = append(delivered[r.engine], memory.NewDisplay(shown.ID, field, shown.Title, shown.Body))
	}
	measureBudget(&out, &out.BudgetUsed)
	if len(delivered) == 0 {
		_ = a.Engine.NoteDisplayed(ctx, memory.LookupDisplay, nil)
	} else {
		delivered.account(ctx, memory.LookupDisplay)
	}
	return out, nil
}
