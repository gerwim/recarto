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
func (tools Catalogue) relatedCode(ctx context.Context, matches []taskMatch, hints graph.TaskHints) (taskEvidence, error) {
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
		return taskEvidence{note: tools.hint("Multiple definitions match. Pass one ref as symbol to trace_call_path.",
			"Multiple definitions match. Specify the file and symbol.")}, nil
	}
	rc := m.repo.rc
	nodes, more, err := rc.Graph.DirectCalls(ctx, rc.Git.Worktree, m.hit, hints, taskCallLimit)
	if err != nil {
		return taskEvidence{}, err
	}
	out := taskEvidence{more: more}
	if len(nodes) == 0 {
		out.note = "No direct " + hints.Direction + " at medium or high confidence. " +
			tools.hint("Check find_references for other uses.", "Search for other uses by name.")
		if hints.WantsTests {
			out.note = "No direct test callers at medium or high confidence. " +
				tools.hint("Try analyze_impact for indirect tests.", "Search the tests by name.")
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

// Both kinds of explanations can show direct links within the page.
// A structural overview also collects one direct test in its snapshot.
func linkedEvidence(matches []taskMatch, hints graph.TaskHints, overview bool) taskEvidence {
	var out taskEvidence
	for _, m := range matches {
		if m.repo.fresh.State != graph.Fresh {
			out.more = true
			continue
		}
		rc := m.repo.rc
		for _, target := range matches {
			if rc != target.repo.rc {
				continue
			}
			site, ok := m.hit.CallTo(target.hit)
			if !ok {
				continue
			}
			if overview && len(out.calls) == taskCallLimit {
				out.more = true
				break
			}
			out.calls = append(out.calls, TaskCall{
				Repo: m.repo.label, Caller: m.hit.QualifiedName, Callee: target.hit.QualifiedName,
				Path: m.hit.Path, Line: site.Line, Confidence: site.Confidence,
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
	if !overview {
		out.compactCalls()
	}
	return out
}

// Keep two links in a general explanation. Prefer a second pair of
// operations to another example of the first caller. An explicit graph
// lookup or a structural overview keeps the full taskCallLimit.
func (out *taskEvidence) compactCalls() {
	if len(out.calls) <= 2 {
		return
	}
	first := out.calls[0]
	seen := func(repo, symbol string) bool {
		return first.Repo == repo && (symbol == first.Caller || symbol == first.Callee)
	}
	for _, c := range out.calls[1:] {
		if !seen(c.Repo, c.Caller) && !seen(c.Repo, c.Callee) {
			out.calls[1] = c
			break
		}
	}
	out.calls = out.calls[:2]
	out.more = true
}

func (out *TaskContextOutput) addTaskCalls(links taskEvidence, i, budget int) {
	if i < len(links.calls) && !appendWithin(&out.Calls, links.calls[i], out, &out.BudgetUsed, budget) {
		out.Truncated = true
	}
	if i == 0 && links.note != "" && !appendWithin(&out.Notes, links.note, out, &out.BudgetUsed, budget) {
		out.Truncated = true
	}
}
