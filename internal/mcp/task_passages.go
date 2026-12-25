package mcp

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/retrieval"
)

const sourceOversize = "Source exceeds budget. Use ref with get_code_snippet."

func (tools Catalogue) oversizeNote() string {
	return tools.coreHint(sourceOversize, "Source exceeds budget. Read the listed file and line.")
}

type passagePolicy struct {
	adaptive       bool
	expand         expansion
	selectPassages func(retrieval.Query, []retrieval.Candidate, int, func(retrieval.Passage) int) []retrieval.Passage
}

var passagePolicies = map[string]passagePolicy{
	"auto_v1":     {adaptive: true, expand: callsOrMembers, selectPassages: retrieval.Select},
	"passages_v1": {expand: callsOrMembers, selectPassages: retrieval.Select},
}

func (p passagePolicy) needsNarrowing(lead taskMatch, clues graph.TaskHints) bool {
	if lead.ambiguous {
		return true
	}
	return !p.adaptive && (lead.source == fileOutline || clues.Definition && clues.WantsTests)
}

// Exact relationships, ambiguous names, file outlines and structural
// overviews have their own presentation. Never pick an overload by score.
func passageRequest(matches []taskMatch, clues graph.TaskHints) bool {
	return len(matches) > 0 && !slices.ContainsFunc(matches, func(m taskMatch) bool { return m.ambiguous }) &&
		(matches[0].source != fileOutline || len(matches) == 1) &&
		clues.Direction == "" && !clues.WantsTests && !clues.TypeQuestion() && !hasOverview(matches)
}

func passageRow(symbol TaskSymbol, hit graph.SearchResult, p retrieval.Passage) TaskSymbol {
	if p.Excerpt {
		symbol.Excerpt, symbol.StartLine, symbol.EndLine = p.Text, p.StartLine, p.EndLine
		symbol.Signature, symbol.Ref = taskSignature(hit.Signature), hit.Ref()
	} else {
		symbol.Snippet = p.Text
		if symbol.Line != p.StartLine {
			symbol.StartLine = p.StartLine
		}
	}
	return symbol
}

// Reserve the envelope once, including status and the widest possible
// budget_used. Charge each candidate one comma, canceling the first in
// the envelope. Then the byte costs of any pair are exactly additive.
func (out TaskContextOutput) passageCapacity(budget int) int {
	out.Truncated = false
	out.BudgetUsed = budget
	out.Symbols = []TaskSymbol{{}}
	encoded, _ := json.Marshal(out)
	empty, _ := json.Marshal(TaskSymbol{})
	return ledger.Capacity(budget) - (len(encoded) - len(empty) - 1)
}

type passagePlan struct {
	taskRequest
	repos  []repoState
	policy passagePolicy
	budget int
}

func (plan passagePlan) assemble(ctx context.Context, a *app.App, out TaskContextOutput, matches []taskMatch) (TaskContextOutput, error) {
	clues, policy, budget := plan.clues, plan.policy, plan.budget
	var resolved []string
	if matches[0].source == namedTask {
		resolved = clues.Names
	}
	query := retrieval.Interpret(plan.code, resolved)
	// A numeric condition can distinguish near-identical declarations.
	// Check the lookahead result already fetched for truncation before
	// applying the display limit. Keep the normal scope for navigation.
	limit := taskSymbolLimit
	if matches[0].source == rankedTask && query.HasNumber() {
		limit++
	}
	pool := passageSeeds(matches[:min(len(matches), limit)])
	pool.expand(ctx, policy.expand, clues, query.Residual())
	symbols, partial := taskLocations(ctx, a, pool.matches)
	if err := pool.read(ctx); err != nil {
		return TaskContextOutput{}, err
	}
	out.Truncated = out.Truncated || pool.partial || partial
	view := passageView{pool: pool, symbols: symbols, query: query, policy: policy}
	selectCap := out.passageCapacity(budget)
	keepAllLocations := policy.adaptive && matches[0].source == rankedTask && !plan.leadNeedsPrimarySource(matches[0]) && rankedWhereQuestion.MatchString(plan.code)
	if keepAllLocations && len(symbols) > 1 {
		reserve := 0
		for i := 1; i < min(taskSymbolLimit, len(symbols)); i++ {
			reserve += passageCost(symbols[i])
		}
		if selectCap > reserve {
			selectCap -= reserve
		} else {
			selectCap = 0
		}
	}
	chosen := policy.selectPassages(query, pool.sources, selectCap, view.cost)
	if keepAllLocations && len(chosen) == 0 {
		return plan.assembleLocations(ctx, a, out, matches, true)
	}
	location := query.Companion(pool.sources, chosen)
	planned := len(chosen)
	scope := pool.memorySubjects(matches, chosen)
	notes, incomplete, err := plan.taskMemories(ctx, a, plan.repos, scope)
	if err != nil {
		return TaskContextOutput{}, err
	}
	out.Truncated = out.Truncated || incomplete || len(notes) > taskMemoryLimit
	notes = notes[:min(len(notes), taskMemoryLimit)]
	delivered := memoryPage{}
	addNote := func(note scopedResult) {
		out.addTaskMemory(note, plan.taskRequest, scope, budget, delivered)
	}
	topIndex := 0
	if len(chosen) > 0 {
		topIndex = chosen[0].Index
	}
	if len(notes) > 0 && (plan.history || notes[0].pin() || plan.cause && notes[0].Record.Kind == memory.KindBug) {
		addNote(notes[0])
		notes = notes[1:]
		chosen = view.refit(chosen, out.passageCapacity(budget))
	}
	// Resolve memory first. An optional continuation cannot grant
	// additional scope or displace a selected record.
	if policy.adaptive && len(notes) == 0 {
		chosen = view.continueCall(ctx, a, &out, chosen, budget)
	}
	if len(chosen) == 1 && len(notes) == 0 && len(clues.Names)+len(clues.Files) == 0 &&
		policy.expand != locationsOnly && !clues.Definition && !plan.history && plan.needsSource(matches[0]) {
		chosen = view.support(ctx, a, &out, chosen, budget)
	}
	usage := view.addSource(&out, chosen, topIndex, budget, plan.tools)
	for _, note := range notes {
		addNote(note)
	}
	view.addConnection(&out, chosen, budget)
	if policy.adaptive && matches[0].source == rankedTask {
		view.addAlternatives(ctx, &out, chosen, clues, budget)
	} else if location >= 0 && len(chosen) == planned && chosen[0].Index == topIndex {
		// Memory can displace an optional location. A location cannot
		// expand memory scope or earn credit for delivered source.
		out.addTaskSymbol(symbols[location], budget)
	}
	if policy.expand == callsOrMembers {
		member, err := plan.addTypeMember(ctx, &out, matches, budget, pool.spent)
		if err != nil {
			return TaskContextOutput{}, err
		}
		usage = append(usage, member)
	}
	plan.addSuggestion(&out, budget)
	for i, p := range chosen {
		next := query.WithInput(p, view.pool.sources[p.Index].Definition)
		out.includeInput(i, next, budget, matches[0].source == rankedTask)
	}
	return out.finish(ctx, budget, delivered, usage...)
}

type passageView struct {
	pool    passagePool
	symbols []TaskSymbol
	query   retrieval.Query
	policy  passagePolicy
}

func (v passageView) row(p retrieval.Passage) TaskSymbol {
	s := passageRow(v.symbols[p.Index], v.pool.matches[p.Index].hit, p)
	if v.pool.sources[p.Index].Origin == retrieval.Member {
		s.Relation = "same_owner"
	}
	return s
}

func (v passageView) cost(p retrieval.Passage) int {
	return passageCost(v.row(p))
}

func passageCost(s TaskSymbol) int {
	data, _ := json.Marshal(s)
	return len(data) + 1
}

// After reserving a requested record, offer cheaper representations of
// the same definitions. A note must never recruit new code.
func (v passageView) refit(chosen []retrieval.Passage, capacity int) []retrieval.Passage {
	size := 0
	for _, p := range chosen {
		size += v.cost(p)
	}
	if size <= capacity {
		return chosen
	}
	reduced := slices.Clone(v.pool.sources)
	for i := range reduced {
		if !slices.ContainsFunc(chosen, func(p retrieval.Passage) bool { return i == p.Index }) {
			reduced[i].Definition = graph.SourceDefinition{}
		}
	}
	return v.policy.selectPassages(v.query, reduced, capacity, v.cost)
}

func (v passageView) addSource(out *TaskContextOutput, chosen []retrieval.Passage, topIndex, budget int, tools Catalogue) []graph.SnippetUsage {
	var usage []graph.SnippetUsage
	out.Truncated = out.Truncated || len(chosen) < len(v.pool.matches)
	if len(chosen) == 0 {
		out.Truncated = true
		top := v.symbols[topIndex]
		top.Ref = v.pool.matches[topIndex].hit.Ref()
		if !appendWithin(&out.Symbols, top, out, &out.BudgetUsed, budget) {
			out.addTaskSymbol(v.symbols[topIndex], budget)
		}
		reason := tools.oversizeNote()
		if v.pool.sources[topIndex].Definition.Text == "" {
			reason = "No verified source available for the leading match."
		}
		appendWithin(&out.Notes, reason, out, &out.BudgetUsed, budget)
	}
	for _, p := range chosen {
		out.Symbols = append(out.Symbols, v.row(p))
		if p.Excerpt {
			out.Truncated = true
		} else {
			usage = append(usage, v.pool.sources[p.Index].Definition.Usage(p.Text))
		}
	}
	return usage
}

func (v passageView) addConnection(out *TaskContextOutput, chosen []retrieval.Passage, budget int) {
	if len(chosen) != 2 || len(out.Calls) != 0 {
		return
	}
	site, reverse, ok := v.pool.sources[chosen[1].Index].Connection(chosen[0], chosen[1])
	if !ok {
		return
	}
	from, to := out.Symbols[0], out.Symbols[1]
	if reverse {
		from, to = to, from
	}
	out.addPassageCall(from, to, site, budget)
}

func passageCall(from, to TaskSymbol, site retrieval.Call) TaskCall {
	return TaskCall{Repo: from.Repo, Caller: from.Symbol, Callee: to.Symbol, Path: from.Path, Line: site.Line, Confidence: site.Confidence}
}

func (out *TaskContextOutput) addPassageCall(from, to TaskSymbol, site retrieval.Call, budget int) {
	call := passageCall(from, to, site)
	if !appendWithin(&out.Calls, call, out, &out.BudgetUsed, budget) {
		out.Truncated = true
	}
}

// Reserve all selected evidence first. A ranked result can spend its
// optional signature on source if the versioned reference stays visible.
// Keep signatures used to distinguish explicit subjects and overloads.
func (out *TaskContextOutput) includeInput(i int, next retrieval.Passage, budget int, ranked bool) {
	row := &out.Symbols[i]
	if !next.Excerpt || len(next.Text) <= len(row.Excerpt) {
		return
	}
	before, used := *row, out.BudgetUsed
	row.Excerpt, row.StartLine, row.EndLine = next.Text, next.StartLine, next.EndLine
	if measureBudget(out, &out.BudgetUsed) <= budget {
		return
	}
	if ranked && row.Ref != "" && row.Signature != "" {
		row.Signature = ""
		if measureBudget(out, &out.BudgetUsed) <= budget {
			return
		}
	}
	*row, out.BudgetUsed = before, used
}
