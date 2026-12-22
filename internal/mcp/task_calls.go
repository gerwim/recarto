package mcp

import (
	"context"
	"slices"

	"github.com/gerwim/recarto/internal/graph"
)

// TaskCall always identifies the line in the caller, including for outgoing
// questions. The two endpoints make direction explicit without a legend.
type TaskCall struct {
	Repo       string `json:"repo,omitempty"`
	Caller     string `json:"caller"`
	Callee     string `json:"callee"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Confidence string `json:"confidence"`
	IsTest     bool   `json:"is_test,omitempty"`
}

const taskCallLimit = 4

type taskEvidence struct {
	tests []TaskTest
	calls []TaskCall
	note  string
	more  bool
}

// For an explicit call question, spend the graph budget on direct edges.
// Never walk a guess or substitute the first of several matching overloads.
func relatedCode(ctx context.Context, matches []taskMatch, hints graph.TaskHints) (taskEvidence, error) {
	if hints.TypeQuestion() {
		if len(matches) == 0 {
			return taskEvidence{note: "No direct type relationships matched in the index."}, nil
		}
		return taskEvidence{}, nil
	}
	if hints.Definition && !hints.WantsTests && len(matches) > 0 && matches[0].source == namedTask {
		// A resolved definition question needs no indirect test expansion.
		return taskEvidence{}, nil
	}
	if hints.Direction == "" {
		if hints.ExcludeTests {
			return taskEvidence{}, nil
		}
		tests, more := taskTests(ctx, matches)
		return taskEvidence{tests: tests, more: more}, nil
	}
	if len(matches) == 0 || matches[0].source != namedTask {
		return taskEvidence{note: "No exact indexed definition for this call lookup."}, nil
	}
	m := matches[0]
	if m.ambiguous {
		return taskEvidence{note: "Multiple definitions match. Pass one ref as symbol to trace_call_path."}, nil
	}
	rc := m.repo.rc
	nodes, more, err := rc.Graph.DirectCalls(ctx, rc.Git.Worktree, m.hit, hints, taskCallLimit)
	if err != nil {
		return taskEvidence{}, err
	}
	out := taskEvidence{more: more}
	if len(nodes) == 0 {
		out.note = "No direct " + hints.Direction + " at medium or high confidence. Check find_references for other uses."
		if hints.WantsTests {
			out.note = "No direct test callers at medium or high confidence. Try analyze_impact for indirect tests."
		}
	}
	for _, n := range nodes {
		call := TaskCall{Repo: m.repo.label, Line: n.CallLine, Confidence: n.Confidence}
		if hints.Direction == "callers" {
			call.Caller, call.Callee = n.QualifiedName, m.hit.QualifiedName
			call.Path, call.IsTest = n.Path, n.IsTest
		} else {
			call.Caller, call.Callee = m.hit.QualifiedName, n.QualifiedName
			call.Path, call.IsTest = m.hit.Path, m.hit.IsTest()
		}
		out.calls = append(out.calls, call)
	}
	return out, nil
}

func hasOverview(matches []taskMatch) bool {
	return slices.ContainsFunc(matches, func(m taskMatch) bool { return m.hit.OverviewMatch() })
}

// Show the direct links that explain the selection, and at most one
// test of an operation. Expanding indirect impacts of a central type can
// produce hundreds of unrelated test suggestions.
func overviewEvidence(matches []taskMatch, hints graph.TaskHints) taskEvidence {
	var out taskEvidence
	for _, m := range matches {
		rc := m.repo.rc
		for _, target := range matches {
			if rc != target.repo.rc {
				continue
			}
			line, confidence, ok := m.hit.OverviewCallTo(target.hit)
			if !ok {
				continue
			}
			if len(out.calls) == taskCallLimit {
				out.more = true
				break
			}
			out.calls = append(out.calls, TaskCall{
				Repo: m.repo.label, Caller: m.hit.QualifiedName, Callee: target.hit.QualifiedName,
				Path: m.hit.Path, Line: line, Confidence: confidence,
			})
		}
		if hints.ExcludeTests {
			continue
		}
		t, count := m.hit.OverviewTest()
		if count == 0 {
			continue
		}
		if len(out.tests) != 0 {
			out.more = true
			continue
		}
		out.more = out.more || count > 1
		out.tests = append(out.tests, TaskTest{Repo: m.repo.label, Path: t.Path, Line: t.CallLine,
			Symbol: t.QualifiedName, For: m.hit.QualifiedName, Confidence: t.Confidence})
	}
	return out
}

func (out *TaskContextOutput) addTaskCalls(links taskEvidence, i, budget int) {
	if i < len(links.calls) && !appendWithin(&out.Calls, links.calls[i], out, &out.BudgetUsed, budget) {
		out.Truncated = true
	}
	if i == 0 && links.note != "" && !appendWithin(&out.Notes, links.note, out, &out.BudgetUsed, budget) {
		out.Truncated = true
	}
}
