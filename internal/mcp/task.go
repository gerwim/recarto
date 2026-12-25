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
	CandidateSymbols []string `json:"candidate_symbols,omitempty" jsonschema:"up to 8 likely API names as hints"`
	Evidence         string   `json:"evidence,omitempty" jsonschema:"pass auto_v1 for behavior, code or settings; passages_v1 for focused excerpts. Omit include_snippet."`
	Overview         bool     `json:"overview,omitempty" jsonschema:"map a feature and its calls"`
	IncludeSnippet   bool     `json:"include_snippet,omitempty" jsonschema:"whole top definition if unique and it fits"`
	Task             string   `json:"task" jsonschema:"original question, symbol or file"`
	TokenBudget      int      `json:"token_budget,omitempty"`
	Repo             string   `json:"repo,omitempty"`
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
	Excerpt   string `json:"excerpt,omitempty"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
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
	Repo      string      `json:"repo,omitempty"`
	Scope     string      `json:"scope,omitempty"`
	ID        string      `json:"id"`
	Kind      memory.Kind `json:"kind"`
	Title     string      `json:"title,omitempty"`
	Fix       string      `json:"fix,omitempty"`
	RootCause string      `json:"root_cause,omitempty"`
	For       string      `json:"for,omitempty"`
	Excerpt   string      `json:"excerpt,omitempty"`
	Caveat    string      `json:"caveat,omitempty"`
}

type TaskContextOutput struct {
	Symbols    []TaskSymbol   `json:"symbols,omitempty"`
	Matches    []ContentMatch `json:"matches,omitempty"`
	Tests      []TaskTest     `json:"tests,omitempty"`
	Calls      []TaskCall     `json:"calls,omitempty"`
	Memories   []TaskMemory   `json:"memories,omitempty"`
	Notes      []string       `json:"notes,omitempty"`
	Truncated  bool           `json:"truncated"`
	BudgetUsed int            `json:"budget_used"`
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
		// In an explanation let both operations contribute a test before
		// filling the remaining slot with further examples of the first.
		balance := m.hit.BehaviorMatch()
		first := true
		for _, site := range m.hit.TestsForTask(impact.Tests) {
			if site.Confidence == "low" {
				continue
			}
			if slices.ContainsFunc(tests, func(t TaskTest) bool {
				return t.Repo == m.repo.label && t.Path == site.Path && t.Line == site.Line && t.Symbol == site.Symbol
			}) {
				continue
			}
			test := TaskTest{Repo: m.repo.label, Path: site.Path, Line: site.Line,
				Symbol: site.Symbol, For: m.hit.QualifiedName, Confidence: site.Confidence}
			if balance && first && len(tests) > 1 {
				tests = slices.Insert(tests, 1, test)
			} else {
				tests = append(tests, test)
			}
			first = false
			if len(tests) > taskTestLimit {
				tests = tests[:taskTestLimit]
				more = true
				if !balance || checked == 2 {
					return tests, more
				}
				break
			}
		}
	}
	return tests, more
}

func taskLocation(repo repoState, r graph.SearchResult) TaskSymbol {
	return TaskSymbol{Repo: repo.label, Symbol: r.QualifiedName, Kind: r.Kind, Path: r.Path,
		Line: r.Line, Relation: r.Relation, Match: r.Match}
}

// taskLocations annotates only matching definitions. It never includes a
// general change log or source bodies in a task response.
func taskLocations(ctx context.Context, a *app.App, matches []taskMatch) ([]TaskSymbol, bool) {
	var symbols []TaskSymbol
	partial := false
	changes := map[*app.RepoContext][]graph.Delta{}
	for _, m := range matches {
		rc, r := m.repo.rc, m.hit
		s := taskLocation(m.repo, r)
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
func (out *TaskContextOutput) addTaskSnippet(ctx context.Context, matches []taskMatch, budget int, tools Catalogue) graph.SnippetUsage {
	match := matches[0]
	if match.hit.NodeID == "" {
		out.Truncated = true
		appendWithin(&out.Notes, "No indexed definition for this base type.", out, &out.BudgetUsed, budget)
		return graph.SnippetUsage{}
	}
	if match.ambiguous || (match.source == fileOutline && len(matches) > 1) {
		note := "Only the file matched. Name a definition to include its body."
		if match.ambiguous {
			note = tools.coreHint("Multiple definitions match. Pass a ref as symbol to the recarto MCP tool get_code_snippet.",
				"Multiple definitions match. Read the relevant file at the listed line.")
		}
		out.Truncated = true
		appendWithin(&out.Notes, note, out, &out.BudgetUsed, budget)
		return graph.SnippetUsage{}
	}
	if match.repo.fresh.State != graph.Fresh {
		out.Truncated = true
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

// Keep the two main results and any directly linked steps named
// in the question. A full definition can displace later alternatives.
func processPrefix(matches []taskMatch) int {
	for i := len(matches) - 1; i >= 2; i-- {
		if matches[i].hit.NamedStep(matches[0].hit) {
			return i + 1
		}
	}
	return min(2, len(matches))
}

// Keep a ranked prefix so every connecting call and test refers to
// a visible definition. Zero defers snippet selection to the caller.
func (out *TaskContextOutput) addRankedLocations(ctx context.Context, matches []taskMatch, symbols []TaskSymbol, bodyAfter, budget int, tools Catalogue) graph.SnippetUsage {
	var usage graph.SnippetUsage
	for i, symbol := range symbols {
		if !appendWithin(&out.Symbols, symbol, out, &out.BudgetUsed, budget) {
			out.Truncated = true
			break
		}
		if i+1 == bodyAfter {
			usage = out.addTaskSnippet(ctx, matches, budget, tools)
		}
	}
	return usage
}

// GetTaskContext joins the minimum useful evidence for a task in one call.
// Share one budget across complete rows, giving direct answers first priority.
func GetTaskContext(ctx context.Context, a *app.App, in TaskContextInput) (TaskContextOutput, error) {
	return AllTools.getTaskContext(ctx, a, in)
}

func (tools Catalogue) getTaskContext(ctx context.Context, a *app.App, in TaskContextInput) (TaskContextOutput, error) {
	var out TaskContextOutput
	in.Task = strings.TrimSpace(in.Task)
	if in.Task == "" || len(in.Task) > 2048 {
		return out, fmt.Errorf("describe the task in 1 to 2048 bytes")
	}
	if secretfilter.CheckText("task", in.Task) != nil {
		return out, fmt.Errorf("remove credentials from the task description")
	}
	names, err := taskCandidates(in.CandidateSymbols)
	if err != nil {
		return out, err
	}
	in.CandidateSymbols = names
	budget, err := tokenBudget(in.TokenBudget, 550)
	if err != nil {
		return out, err
	}
	policy, enabled := passagePolicies[in.Evidence]
	if in.Evidence != "" && (!enabled || in.IncludeSnippet) {
		return out, fmt.Errorf("use evidence auto_v1 or passages_v1 without include_snippet")
	}
	request := planTask(in, enabled)
	request.tools = tools
	search := in
	search.Task = request.code
	rs, matches, searched, err := request.prepareSearch(ctx, a, search)
	if err != nil {
		return out, err
	}
	out.Notes = contextNotes(rs)
	if request.settings != nil {
		settings, found, err := request.settingContext(ctx, a, rs, out, budget)
		if err != nil || found {
			return settings, err
		}
	}
	if request.literal != "" {
		return request.literalContext(ctx, a, rs, out, budget)
	}
	clues := request.clues
	if !searched {
		matches, err = taskMatches(ctx, rs, search, clues)
		if err != nil {
			return out, err
		}
	}
	request.candidate, err = request.suggestion(ctx, rs, matches)
	if err != nil {
		return out, err
	}
	plan := passagePlan{taskRequest: request, repos: rs, policy: policy, budget: budget}
	if enabled && passageRequest(matches, clues) && (!policy.adaptive || request.needsSource(matches[0])) {
		out.Truncated = len(matches) > taskSymbolLimit
		return plan.assemble(ctx, a, out, matches)
	}
	return plan.assembleLocations(ctx, a, out, matches, enabled)
}

// Location responses keep memory scope separate from the visible matches.
// A named subject can have additional definitions outside the first page.
type locationPage struct {
	matches, scope []taskMatch
	symbols        []TaskSymbol
	notes          []scopedResult
	evidence       taskEvidence
	includeSnippet bool
	usage          graph.SnippetUsage
}

func (plan passagePlan) assembleLocations(ctx context.Context, a *app.App, out TaskContextOutput, matches []taskMatch, enabled bool) (TaskContextOutput, error) {
	page := locationPage{matches: matches[:min(len(matches), taskSymbolLimit)], includeSnippet: plan.in.IncludeSnippet}
	scope := page.matches
	if enabled && len(matches) > 0 && matches[0].source == namedTask {
		scope = matches
	}
	page.scope = locationSubjects(scope)
	notes, incomplete, err := plan.taskMemories(ctx, a, plan.repos, page.scope)
	if err != nil {
		return out, err
	}
	page.notes = notes
	if enabled && len(page.matches) > 0 && plan.policy.needsNarrowing(page.matches[0], plan.clues) {
		// Preserve the narrowing instructions and requested test evidence.
		page.includeSnippet = true
	}
	var partial bool
	page.symbols, partial = taskLocations(ctx, a, page.matches)
	if err := page.collectEvidence(ctx, plan, &out); err != nil {
		return out, err
	}
	if plan.candidate == nil && (enabled || len(plan.clues.Files) != 0) && len(page.matches) == 0 &&
		(plan.clues.Definition || len(notes) == 0) && page.evidence.note == "" {
		page.evidence.note = "No supported match in the index."
		if len(plan.clues.Files) > 0 {
			page.evidence.note = "No matching definition in the named files."
		}
	}
	out.Truncated = out.Truncated || len(matches) > taskSymbolLimit || incomplete || partial || page.evidence.more || len(notes) > taskMemoryLimit
	return page.finish(ctx, plan, out)
}

func (p *locationPage) collectEvidence(ctx context.Context, plan passagePlan, out *TaskContextOutput) error {
	overview := hasOverview(p.matches)
	process := !overview && len(p.matches) > 0 && p.matches[0].hit.BehaviorMatch()
	if !overview && !process {
		var err error
		p.evidence, err = plan.tools.relatedCode(ctx, p.matches, plan.clues)
		return err
	}
	// A requested body can precede alternatives when no memory
	// competes for space. Keep the usual interleaving otherwise.
	bodyAfter := 0
	if process && p.includeSnippet && len(p.notes) == 0 {
		bodyAfter = processPrefix(p.matches)
	}
	p.usage = out.addRankedLocations(ctx, p.matches, p.symbols, bodyAfter, plan.budget, plan.tools)
	if bodyAfter > 0 && len(out.Symbols) >= bodyAfter {
		p.includeSnippet = false
	}
	p.matches = p.matches[:len(out.Symbols)]
	p.symbols = nil
	p.evidence = linkedEvidence(p.matches, plan.clues, overview)
	if process && !plan.clues.ExcludeTests {
		tests, incomplete := taskTests(ctx, p.matches)
		p.evidence.tests = tests
		p.evidence.more = p.evidence.more || incomplete
	}
	return nil
}

// Interleave independent results and charge only the snippets that fit.
func (p *locationPage) finish(ctx context.Context, plan passagePlan, out TaskContextOutput) (TaskContextOutput, error) {
	budget := plan.budget
	delivered := memoryPage{}
	for i := 0; i < taskSymbolLimit; i++ {
		if i < len(p.symbols) {
			out.addTaskSymbol(p.symbols[i], budget)
		}
		out.addTaskCalls(p.evidence, i, budget)
		if i < len(p.notes) && i < taskMemoryLimit {
			out.addTaskMemory(p.notes[i], plan.taskRequest, p.scope, budget, delivered)
		}
		if i < len(p.evidence.tests) && !appendWithin(&out.Tests, p.evidence.tests[i], &out, &out.BudgetUsed, budget) {
			out.Truncated = true
		}
		if i == 0 && p.includeSnippet && len(out.Symbols) > 0 {
			if p.evidence.note != "" && p.matches[0].ambiguous {
				out.Truncated = true
			} else {
				p.usage = out.addTaskSnippet(ctx, p.matches, budget, plan.tools)
			}
		}
	}
	var extra []graph.SnippetUsage
	if plan.policy.expand == callsOrMembers && len(p.matches) > 0 && p.matches[0].ambiguous &&
		(!plan.policy.adaptive || plan.needsSource(p.matches[0])) {
		var err error
		extra, err = plan.explainAlternatives(ctx, &out, p.matches, budget)
		if err != nil {
			return TaskContextOutput{}, err
		}
	}
	plan.addSuggestion(&out, budget)
	return out.finish(ctx, budget, delivered, append(extra, p.usage)...)
}

// Record only the evidence that survived the final wire budget.
func (out TaskContextOutput) finish(ctx context.Context, budget int, delivered memoryPage, usage ...graph.SnippetUsage) (TaskContextOutput, error) {
	if measureBudget(&out, &out.BudgetUsed) > budget {
		return TaskContextOutput{}, fmt.Errorf("raise token_budget to fit index status")
	}
	delivered.account(ctx, memory.TaskDisplay)
	graph.RecordSnippets(ctx, usage...)
	return out, nil
}
