package mcp

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"slices"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/memory"
)

type ListMemoryInput struct {
	Kind        string `json:"kind,omitempty"`
	Branch      string `json:"branch,omitempty" jsonschema:"default all branches"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 20"`
	Offset      int    `json:"offset,omitempty"`
	TokenBudget int    `json:"token_budget,omitempty"`
}

type ListMemoryOutput struct {
	Count    int          `json:"count"`
	Memories []MemoryView `json:"memories"`
	PageInfo
}

type listedMemory struct {
	target app.MemoryTarget
	record *memory.Record
}

func (item listedMemory) preview(ctx context.Context, a *app.App) (MemoryView, error) {
	var v MemoryView
	if item.target.Workspace {
		v = viewOf(item.record)
		v.Scope = scopeWorkspace
	} else {
		rc := item.target.Repo
		var err error
		v, err = viewOfWithWorktree(ctx, rc.Engine, rc.Git.Worktree, item.record)
		if err != nil {
			return MemoryView{}, err
		}
		if rc.Engine != a.Engine {
			v.Repo = repoLabel(a, rc)
		}
	}
	const previewBytes = 220
	if len(v.Body) > previewBytes {
		v.Body = bytePrefix(v.Body, previewBytes)
		v.BodyTruncated = true
	}
	return v, nil
}

// listMemory merges by modification time before paging. Each store need
// only return enough records to fill this page plus one to detect more.
// Only records on the requested page need expensive anchor checks.
func listMemory(ctx context.Context, a *app.App, in ListMemoryInput) (ListMemoryOutput, error) {
	out := ListMemoryOutput{Memories: []MemoryView{}}
	if in.Limit == 0 {
		in.Limit = 20
	}
	if in.Limit < 0 || in.Offset < 0 || in.Offset >= math.MaxInt-in.Limit {
		return out, fmt.Errorf("invalid limit or offset")
	}
	end := in.Offset + in.Limit
	var records []listedMemory
	for _, target := range a.MemoryTargets() {
		f := memory.ListFilter{Kind: memory.Kind(in.Kind), Branch: in.Branch, Limit: end + 1}
		if target.Workspace {
			f.Branch = ""
		}
		rows, err := target.Engine.List(ctx, f)
		if err != nil {
			if target.Engine == a.Engine {
				return out, err
			}
			out.Truncated = true
			continue
		}
		for _, record := range rows {
			records = append(records, listedMemory{target, record})
		}
	}
	slices.SortStableFunc(records, func(a, b listedMemory) int {
		return cmp.Or(cmp.Compare(b.record.UpdatedAt, a.record.UpdatedAt), cmp.Compare(a.record.ID, b.record.ID))
	})
	out.Truncated = out.Truncated || end < len(records)
	for _, item := range records[min(in.Offset, len(records)):min(end, len(records))] {
		v, err := item.preview(ctx, a)
		if err != nil {
			return ListMemoryOutput{}, err
		}
		out.Memories = append(out.Memories, v)
	}
	out.Count = len(out.Memories)
	err := fitRows(&out, &out.PageInfo, &out.Memories, &out.Count, in.TokenBudget)
	return out, err
}
