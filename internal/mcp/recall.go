package mcp

import (
	"context"
	"sort"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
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
	v := viewOf(r.Record)
	v.Score, v.Caveat, v.MatchedOn = roundScore(r.Score), r.Caveat(), r.MatchedOn()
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
		rq.Branch, rq.Worktree = rc.Git.Branch, rc.Git.Worktree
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

func noteDelivered(ctx context.Context, delivered []scopedResult) {
	byStore := make(map[*memory.Engine][]memory.RecallResult)
	for _, item := range delivered {
		byStore[item.engine] = append(byStore[item.engine], item.RecallResult)
	}
	for eng, rs := range byStore {
		eng.NoteQueryResults(ctx, rs)
	}
}

func recallMemory(ctx context.Context, a *app.App, in RecallMemoryInput) (RecallMemoryOutput, error) {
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
	out := RecallMemoryOutput{Memories: []MemoryView{}, Truncated: partial}
	var delivered []scopedResult
	for _, r := range merged {
		if in.Limit > 0 && out.Count >= in.Limit {
			out.Truncated = true
			break
		}
		// Reserve at least half the response for task-specific matches
		// after the highest priority pinned guardrail.
		cap := budget
		if r.pin() && out.Count > 0 {
			cap /= 2
		}
		v := r.view()
		out.Memories = append(out.Memories, v)
		out.Count++
		maxBytes := ledger.ByteLimit(cap)
		if len(v.Body) > maxBytes || measureBudget(&out, &out.BudgetUsed) > cap {
			out.Truncated = true
			if out.Count == 1 {
				out.Memories[0].BodyTruncated = true
				out.Memories[0].Body = fitMemory(v.Body, in.TaskHint, maxBytes, func(prefix string) bool {
					out.Memories[0].Body = prefix
					return measureBudget(&out, &out.BudgetUsed) <= cap
				})
			}
			if out.Count > 1 || out.Memories[0].Body == "" {
				out.Count--
				out.Memories = out.Memories[:out.Count]
				continue
			}
		}
		if out.Memories[out.Count-1].BodyTruncated {
			// The ledger counts only the fragment shown in this response.
			record := *r.Record
			record.Body = out.Memories[out.Count-1].Body
			r.Record = &record
		}
		delivered = append(delivered, r)
	}
	measureBudget(&out, &out.BudgetUsed)
	if len(delivered) == 0 {
		a.Engine.NoteQueryResults(ctx, nil)
	} else {
		noteDelivered(ctx, delivered)
	}
	return out, nil
}
