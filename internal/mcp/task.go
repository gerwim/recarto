package mcp

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/secretfilter"
)

type TaskContextInput struct {
	IncludeSnippet bool   `json:"include_snippet,omitempty" jsonschema:"include the top definition's body if unambiguous and it fits"`
	Task           string `json:"task" jsonschema:"short task, optionally naming symbols or files"`
	TokenBudget    int    `json:"token_budget,omitempty"`
	Repo           string `json:"repo,omitempty"`
}

type TaskSymbol struct {
	Repo      string `json:"repo,omitempty"`
	Symbol    string `json:"symbol"`
	Path      string `json:"path,omitempty"`
	Line      int    `json:"line,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Relation  string `json:"relation,omitempty"`
	Match     string `json:"match,omitempty"`
	Change    string `json:"change,omitempty"`
	Ref       string `json:"ref,omitempty"`
	Signature string `json:"signature,omitempty"`
	Snippet   string `json:"snippet,omitempty"`
}

type TaskTest struct {
	Repo       string `json:"repo,omitempty"`
	Path       string `json:"path"`
	Line       int    `json:"line"`
	Symbol     string `json:"symbol,omitempty"`
	For        string `json:"for"`
	Confidence string `json:"confidence"`
}

type TaskMemory struct {
	Repo    string      `json:"repo,omitempty"`
	Scope   string      `json:"scope,omitempty"`
	ID      string      `json:"id"`
	Kind    memory.Kind `json:"kind"`
	Title   string      `json:"title,omitempty"`
	Fix     string      `json:"fix,omitempty"`
	Excerpt string      `json:"excerpt,omitempty"`
	Caveat  string      `json:"caveat,omitempty"`
}

type TaskContextOutput struct {
	Symbols    []TaskSymbol `json:"symbols,omitempty"`
	Tests      []TaskTest   `json:"tests,omitempty"`
	Calls      []TaskCall   `json:"calls,omitempty"`
	Memories   []TaskMemory `json:"memories,omitempty"`
	Notes      []string     `json:"notes,omitempty"`
	Truncated  bool         `json:"truncated"`
	BudgetUsed int          `json:"budget_used"`
}

const (
	taskSymbolLimit = 5
	taskMemoryLimit = 4
	taskTestLimit   = 3
)

// taskTests takes graph evidence from the first two product definitions.
// File-name similarity alone is not evidence that a test exercises a symbol.
func taskTests(ctx context.Context, matches []taskMatch) ([]TaskTest, bool) {
	var tests []TaskTest
	checked := 0
	more := false
	for _, m := range matches {
		if m.ambiguous || m.source == fileOutline || graph.ValueTier(m.hit) != 0 || m.hit.Ref() == "" {
			continue
		}
		if checked == 2 {
			break
		}
		checked++
		rc := m.repo.rc
		impact, err := rc.Graph.Impact(ctx, rc.Git.Worktree, m.hit.Path, m.hit.Ref(), 2)
		if err != nil || len(impact.Roots) == 0 {
			more = true
			continue
		}
		more = more || impact.Truncated
		for _, site := range impact.Tests {
			if site.Confidence == "low" {
				continue
			}
			if slices.ContainsFunc(tests, func(t TaskTest) bool {
				return t.Repo == m.repo.label && t.Path == site.Path && t.Line == site.Line && t.Symbol == site.Symbol
			}) {
				continue
			}
			if len(tests) == taskTestLimit {
				return tests, true
			}
			tests = append(tests, TaskTest{Repo: m.repo.label, Path: site.Path, Line: site.Line,
				Symbol: site.Symbol, For: m.hit.QualifiedName, Confidence: site.Confidence})
		}
	}
	return tests, more
}

// taskLocations annotates only matching definitions. It never includes a
// general change log or source bodies in a task response.
func taskLocations(ctx context.Context, a *app.App, matches []taskMatch) ([]TaskSymbol, bool) {
	var symbols []TaskSymbol
	partial := false
	changes := map[*app.RepoContext][]graph.Delta{}
	for _, m := range matches {
		rc, r := m.repo.rc, m.hit
		s := TaskSymbol{Repo: m.repo.label, Symbol: r.QualifiedName, Kind: r.Kind, Path: r.Path,
			Line: r.Line, Relation: r.Relation, Match: r.Match}
		if r.NodeID == "" && r.NameOnly() {
			if s.Symbol == "" {
				s.Symbol = r.Name
			}
			symbols = append(symbols, s)
			continue
		}
		if m.ambiguous {
			s.Ref = r.Ref()
			s.Signature = taskSignature(r.Signature)
			// A delta identifies a name and kind, not a particular overload.
			symbols = append(symbols, s)
			continue
		}
		if _, ok := changes[rc]; !ok && a.Features.On(features.RecentChanges) {
			recent, available, err := agents.LiveRange(ctx, a, rc, 128)
			changes[rc] = nil
			if err != nil {
				partial = true
			} else if available {
				changes[rc] = recent.Deltas
				partial = partial || recent.Total > len(recent.Deltas)
			}
		}
		for _, d := range changes[rc] {
			if d.Path == r.Path && d.QualifiedName == r.QualifiedName && d.Kind == r.Kind {
				s.Change = d.Change
				break
			}
		}
		symbols = append(symbols, s)
	}
	return symbols, partial
}

// A one-line definition may include the whole body. Give the agent
// just enough of each declaration to distinguish the alternatives.
func taskSignature(signature string) string {
	s, _, _ := strings.Cut(signature, "{")
	s, _, _ = strings.Cut(s, "=>")
	if secretfilter.CheckText("signature", s) != nil {
		return ""
	}
	return taskPreview(strings.TrimSpace(s))
}

func (out *TaskContextOutput) addTaskSymbol(item TaskSymbol, budget int) {
	if appendWithin(&out.Symbols, item, out, &out.BudgetUsed, budget) {
		return
	}
	out.Truncated = true
	// Keep a usable reference even when a long signature will not fit.
	if item.Signature != "" {
		item.Signature = ""
		appendWithin(&out.Symbols, item, out, &out.BudgetUsed, budget)
	}
}

// addTaskSnippet never returns half a definition. Resolve the exact ranked
// node again and verify its version before sending source to the agent.
func (out *TaskContextOutput) addTaskSnippet(ctx context.Context, matches []taskMatch, budget int) graph.SnippetUsage {
	match := matches[0]
	if match.hit.NodeID == "" {
		out.Truncated = true
		appendWithin(&out.Notes, "No indexed definition for this base type.", out, &out.BudgetUsed, budget)
		return graph.SnippetUsage{}
	}
	if match.ambiguous || (match.source == fileOutline && len(matches) > 1) {
		note := "Only the file matched. Name a definition to include its body."
		if match.ambiguous {
			note = "Multiple definitions match. Pass a ref as symbol to the recarto MCP tool get_code_snippet."
		}
		out.Truncated = true
		appendWithin(&out.Notes, note, out, &out.BudgetUsed, budget)
		return graph.SnippetUsage{}
	}
	rc, hit := match.repo.rc, match.hit
	body, _, err := rc.Graph.ReadSnippet(ctx, rc.Git.Worktree, hit.Path, hit.Ref())
	if err == nil && body.Found && len(body.Snippet) <= ledger.ByteLimit(budget) {
		out.Symbols[0].Snippet = body.Snippet
		if measureBudget(out, &out.BudgetUsed) <= budget {
			return body.Usage
		}
		out.Symbols[0].Snippet = ""
	}
	out.Truncated = true
	return graph.SnippetUsage{}
}

// GetTaskContext joins the minimum useful evidence for a task in one call.
// Share one budget across complete rows, giving direct answers first priority.
func GetTaskContext(ctx context.Context, a *app.App, in TaskContextInput) (TaskContextOutput, error) {
	var out TaskContextOutput
	task := strings.TrimSpace(in.Task)
	if task == "" || len(task) > 2048 {
		return out, fmt.Errorf("describe the task in 1 to 2048 bytes")
	}
	if secretfilter.CheckText("task", task) != nil {
		return out, fmt.Errorf("remove credentials from the task description")
	}
	budget, err := tokenBudget(in.TokenBudget, 550)
	if err != nil {
		return out, err
	}
	rs, err := contextRepos(ctx, a, in.Repo)
	if err != nil {
		return out, err
	}
	out.Notes = contextNotes(rs)
	clues := graph.ParseTask(task)
	matches, err := taskMatches(ctx, rs, task, clues)
	if err != nil {
		return out, err
	}
	more := len(matches) > taskSymbolLimit
	matches = matches[:min(len(matches), taskSymbolLimit)]
	notes, incomplete, err := taskMemories(ctx, a, rs, matches, task, clues.Names, clues.Files)
	if err != nil {
		return out, err
	}
	symbols, partial := taskLocations(ctx, a, matches)
	evidence, err := relatedCode(ctx, matches, clues)
	if err != nil {
		return out, err
	}
	out.Truncated = more || incomplete || partial || evidence.more || len(notes) > taskMemoryLimit
	var delivered []scopedResult
	var usage graph.SnippetUsage
	for i := 0; i < taskSymbolLimit; i++ {
		if i < len(symbols) {
			out.addTaskSymbol(symbols[i], budget)
		}
		out.addTaskCalls(evidence, i, budget)
		if i < len(notes) && i < taskMemoryLimit {
			if kept, ok := out.addTaskMemory(notes[i], task, budget); ok {
				delivered = append(delivered, kept)
			}
		}
		if i < len(evidence.tests) && !appendWithin(&out.Tests, evidence.tests[i], &out, &out.BudgetUsed, budget) {
			out.Truncated = true
		}
		if i == 0 && in.IncludeSnippet && len(out.Symbols) > 0 {
			if evidence.note != "" && matches[0].ambiguous {
				out.Truncated = true
			} else {
				usage = out.addTaskSnippet(ctx, matches, budget)
			}
		}
	}
	if measureBudget(&out, &out.BudgetUsed) > budget {
		return TaskContextOutput{}, fmt.Errorf("raise token_budget to fit index status")
	}
	noteDelivered(ctx, delivered)
	graph.RecordSnippets(ctx, usage)
	return out, nil
}
