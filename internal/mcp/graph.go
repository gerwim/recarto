package mcp

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

// leafName returns the last dotted segment of a (possibly qualified) symbol — the
// identifier to feed a word-boundary reference search. "A.B.Create" → "Create".
func leafName(sym string) string {
	for i := len(sym) - 1; i >= 0; i-- {
		if sym[i] == '.' {
			return sym[i+1:]
		}
	}
	return sym
}

// canonicalIdentifier omits a redundant name only when it can be recovered
// from the qualified name. Keep both when a language uses a distinct leaf.
func canonicalIdentifier(name, qualified string) (outName, outQualified string) {
	// Drop name when it is fully derivable from qualified_name: either an exact copy
	// (top-level funcs, and namespace nodes whose multi-segment name equals the
	// qualified_name) or its trailing identifier segment.
	if qualified != "" && (qualified == name || leafName(qualified) == name) {
		return "", qualified
	}
	return name, qualified
}

// freshWait bounds how long a query waits for an in-flight graph refresh before
// answering from the data it has. Small repos finish their refresh inside the
// wait, keeping the old synchronous feel; a large first index keeps running in
// the background while every tool call returns promptly — a hard requirement,
// since MCP clients time out (and cancel) slow tool calls. A var so tests can
// shrink it.
var freshWait = 3 * time.Second

// ensureFresh lazily refreshes the worktree's graph so query results reflect the
// current checkout (spec §11 query-time freshness) — without ever blocking the
// query on an unbounded reconcile. The refresh runs detached and singleflighted
// (see graph.EnsureFresh); when results may be stale or absent, the returned
// hint says so (empty when fresh). Best-effort: a refresh failure must not fail
// the query — stale results beat no results.
func ensureFresh(ctx context.Context, t *app.RepoContext) string {
	f := t.Graph.EnsureFresh(ctx, t.Git.Worktree,
		graph.NewSource(t.Git.Worktree), graph.WorktreeToken(ctx, t.Git.Worktree, ""), freshWait)
	return freshnessHint(f)
}

// freshnessHint renders an EnsureFresh status for the agent: what state the
// results are in, what is happening, and what to do about it.
func freshnessHint(f graph.Freshness) string {
	switch f.State {
	case graph.FirstIndex:
		return fmt.Sprintf("The code graph for this worktree is still being built in the background (%s); results are empty or incomplete until it finishes — retry this tool shortly.", f.Detail)
	case graph.Refreshing:
		return fmt.Sprintf("A graph refresh is running in the background (%s); results reflect the last completed index and may be slightly stale.", f.Detail)
	}
	return ""
}

// joinHints concatenates two optional hint sentences.
func joinHints(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + " " + b
}

// --- search_graph ---

type SearchGraphInput struct {
	IncludeRefs      bool     `json:"include_refs,omitempty" jsonschema:"include versioned symbol refs"`
	Repo             string   `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Query            string   `json:"query" jsonschema:"question, keywords or symbol"`
	CandidateSymbols []string `json:"candidate_symbols,omitempty" jsonschema:"optional likely identifiers or fragments"`
	Kind             string   `json:"kind,omitempty" jsonschema:"e.g. function, class"`
	Language         string   `json:"language,omitempty"`
	Limit            int      `json:"limit,omitempty"`
	TokenBudget      int      `json:"token_budget,omitempty"`
}
type GraphSymbol struct {
	Ref           string  `json:"ref,omitempty"`
	Repo          string  `json:"repo,omitempty"`
	Name          string  `json:"name,omitempty"`
	QualifiedName string  `json:"qualified_name"`
	Kind          string  `json:"kind"`
	Path          string  `json:"path"`
	Signature     string  `json:"signature,omitempty"`
	Line          int     `json:"line"`
	Score         float64 `json:"score,omitempty"`
	Relation      string  `json:"relation,omitempty"`
	Match         string  `json:"match,omitempty"`
}
type SearchGraphOutput struct {
	Count   int           `json:"count"`
	Results []GraphSymbol `json:"results"`
	Hint    string        `json:"hint,omitempty"`
	Notes   []string      `json:"notes,omitempty"`
	PageInfo
}

// A name supplied by the agent can bridge vocabulary the index lacks.
const weakResultHint = "No strong match. Retry the recarto MCP tool `search_graph` with likely names in candidate_symbols."

// Hints trace_call_path returns when its trace alone may mislead.
const (
	typeTraceHint   = "%s is a type (%s); call traces follow methods, not the declaration. Use the recarto MCP tools find_implementations(%q) for implementers, find_references(%q) for references, or trace_call_path on a specific %s.<Method>."
	noCallersHint   = "%s resolved but has no callers in the graph — it may be an entrypoint, or callers bind dynamically and weren't statically resolved. Use the recarto MCP tool find_references(%q) to find the references the call edges miss."
	testCallersHint = "every caller found is test code — production may reach %s through a wrapper or sibling API the trace can't see. Use the recarto MCP tool find_references(%q) for non-test references."
)

// roundScore trims a relevance score to 4 decimal places for the wire. Scores are
// an ordinal ranking hint, and the ranking is already fixed at full precision
// before projection, so this never reorders results — it only spares the LLM the
// ~15 trailing digits of float64 noise (0.05245901639344262 → 0.0525) on every hit.
func roundScore(s float64) float64 { return math.Round(s*1e4) / 1e4 }

func searchSymbol(r graph.SearchResult, includeRefs bool) GraphSymbol {
	name, qual := canonicalIdentifier(r.Name, r.QualifiedName)
	s := GraphSymbol{Name: name, QualifiedName: qual, Kind: r.Kind, Path: r.Path,
		Signature: r.Signature, Line: r.Line, Score: roundScore(r.Score), Relation: r.Relation, Match: r.Match}
	if includeRefs {
		s.Ref = r.Ref()
	}
	return s
}

func searchGraph(ctx context.Context, a *app.App, in SearchGraphInput) (SearchGraphOutput, error) {
	limit := rowLimit(in.Limit, graph.DefaultSearchLimit, in.TokenBudget)
	// Probe one more result after ranking. An exactly full page can
	// still be complete, including searches for a single definition.
	in.Limit = limit + 1
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return SearchGraphOutput{}, err
	}
	var out SearchGraphOutput
	if served {
		out, err = searchGraphServed(ctx, a, in)
	} else {
		out, err = searchGraphIn(ctx, t, in, ensureFresh(ctx, t))
	}
	if err != nil {
		return out, err
	}
	if len(out.Results) > limit {
		out.Results = out.Results[:limit]
		out.Truncated = true
		if served {
			out.Hint = sharedCapHint(a)
		}
	}
	out.Count = len(out.Results)
	if out.Count == 0 && len(in.CandidateSymbols) == 0 {
		hint := weakResultHint
		if graph.ParseTask(in.Query).TypeQuestion() {
			hint = "No direct type match with an indexed definition. Check find_implementations for unresolved bases."
		}
		out.Hint = joinHints(out.Hint, hint)
	}
	err = fitRows(&out, &out.PageInfo, &out.Results, &out.Count, in.TokenBudget)
	return out, err
}

func searchGraphIn(ctx context.Context, t *app.RepoContext, in SearchGraphInput, fresh string) (SearchGraphOutput, error) {
	res, err := t.Graph.SearchGuided(ctx, t.Git.Worktree, in.Query, in.CandidateSymbols, in.Kind, in.Language, in.Limit)
	if err != nil {
		return SearchGraphOutput{}, err
	}
	out := SearchGraphOutput{Hint: fresh, Results: make([]GraphSymbol, 0, len(res))}
	for _, r := range res {
		out.Results = append(out.Results, searchSymbol(r, in.IncludeRefs))
	}
	return out, nil
}

// --- trace_call_path ---

type TraceCallPathInput struct {
	Repo          string  `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Symbol        string  `json:"symbol" jsonschema:"name, qualified name or ref"`
	Direction     string  `json:"direction,omitempty" jsonschema:"callers or callees (default callees)"`
	Depth         int     `json:"depth,omitempty" jsonschema:"max chain depth (default 3)"`
	MinConfidence float64 `json:"min_confidence,omitempty" jsonschema:"0-1. Default 0 keeps low confidence only as fallback"`
	TokenBudget   int     `json:"token_budget,omitempty"`
}

// TraceHop is one annotated hop in a call chain. Resolution/Confidence/Receiver
// are empty on the root and tell the LLM how each subsequent call was bound.
type TraceHop struct {
	Symbol     string `json:"symbol"`
	Path       string `json:"path,omitempty"`
	Line       int    `json:"line,omitempty"`
	Resolution string `json:"resolution,omitempty"` // local|self|import|typed|static|iface|name|ctor
	Confidence string `json:"confidence,omitempty"` // high|medium|low
	Receiver   string `json:"receiver,omitempty"`   // receiver expr for an ambiguous hop
	IsTest     bool   `json:"is_test,omitempty"`    // hop lives in test code
}
type TraceCallPathOutput struct {
	Chains          [][]TraceHop     `json:"chains"`
	Suggestions     []string         `json:"suggestions,omitempty"`
	Repo            string           `json:"repo,omitempty"`
	Repos           []string         `json:"repos,omitempty"`
	RepoSuggestions []RepoSuggestion `json:"repo_suggestions,omitempty"`
	Notes           []string         `json:"notes,omitempty"`
	// Legend states how to read a chain. The engine roots every chain at the queried
	// symbol, so callers chains are target→caller order — the same shape as callees
	// (target→callee) but the opposite call direction. Without a legend an LLM reads
	// callers backwards. We reverse callers chains so every chain reads in the
	// "calls" direction (entry n calls entry n+1) and describe that here.
	Legend string `json:"legend,omitempty"`
	// Hint steers the agent when a trace dead-ends on a type: call edges target a
	// type's methods, not its declaration, so "who uses this type" is answered by
	// find_implementations / find_references, not trace_call_path.
	Hint string `json:"hint,omitempty"`
	PageInfo
}

func traceCallPath(ctx context.Context, a *app.App, in TraceCallPathInput) (TraceCallPathOutput, error) {
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return TraceCallPathOutput{}, err
	}
	var out TraceCallPathOutput
	if served {
		out, err = traceCallPathServed(ctx, a, in)
	} else {
		out, err = traceIn(ctx, t, in, ensureFresh(ctx, t))
	}
	if err == nil {
		err = fitRows(&out, &out.PageInfo, &out.Chains, nil, in.TokenBudget)
	}
	return out, err
}

func traceIn(ctx context.Context, t *app.RepoContext, in TraceCallPathInput, fresh string) (TraceCallPathOutput, error) {
	dir := in.Direction
	if dir == "" {
		dir = "callees"
	}
	trace, err := t.Graph.TraceCallPath(ctx, t.Git.Worktree, in.Symbol, dir, in.Depth, in.MinConfidence)
	chains, suggestions := trace.Chains, trace.Suggestions
	if err != nil {
		return TraceCallPathOutput{}, err
	}
	out := TraceCallPathOutput{Chains: make([][]TraceHop, 0, len(chains)), Suggestions: suggestions}
	out.Truncated = trace.Truncated
	// A legend only helps when there are chains to read; an unknown-symbol miss
	// returns empty chains + suggestions, where a legend is just noise.
	if len(chains) > 0 {
		if dir == "callers" {
			out.Legend = "each chain reads in the calls direction: entry n calls entry n+1, so the outer caller is first and " + leafName(chains[0][0].Name) + " is last."
		} else {
			out.Legend = "each chain reads in the calls direction: entry n calls entry n+1, so " + leafName(chains[0][0].Name) + " is first and the deepest callee is last."
		}
	}
	for _, ch := range chains {
		hops := make([]TraceHop, len(ch))
		for i, n := range ch {
			hops[i] = TraceHop{
				Symbol: n.Name, Path: n.Path, Line: n.Line,
				Resolution: n.Resolution, Confidence: n.Confidence, Receiver: n.Receiver,
				IsTest: n.IsTest,
			}
		}
		// Reverse callers chains so the structured order matches the legend's "calls"
		// direction (outer caller → … → queried symbol). The engine roots chains at
		// the queried symbol; callees already reads queried→callee, so leave it.
		if dir == "callers" {
			for l, r := 0, len(hops)-1; l < r; l, r = l+1, r-1 {
				hops[l], hops[r] = hops[r], hops[l]
			}
		}
		out.Chains = append(out.Chains, hops)
	}
	// Dead-end: a single root-only chain means the symbol resolved but no call edge
	// was traversed. Steer the agent to the query that answers its real question so
	// it stays in the graph instead of grepping.
	if len(chains) == 1 && len(chains[0]) == 1 {
		root := chains[0][0]
		switch {
		case graph.IsTypeKind(root.Kind):
			// Calls target a type's methods, not its declaration.
			out.Hint = fmt.Sprintf(typeTraceHint,
				root.Name, root.Kind, root.Name, root.Name, root.Name)
		case dir == "callers":
			// Resolved method with no callers: an entrypoint, or call sites bind
			// dynamically/through an interface and weren't statically resolved.
			out.Hint = fmt.Sprintf(noCallersHint,
				root.Name, leafName(root.Name))
		}
	}
	// All callers are tests: without a marker this reads as "dead production
	// code", when the truth is usually a wrapper or sibling API the trace can't
	// see (e.g. SearchContent vs SearchContentWithMeta). Say so and steer to
	// find_references, which sees edges and text.
	if dir == "callers" && out.Hint == "" && len(chains) > 0 {
		anyCaller, allTest := false, true
		for _, hops := range out.Chains {
			if len(hops) < 2 {
				continue
			}
			anyCaller = true
			for _, h := range hops[:len(hops)-1] {
				if !h.IsTest {
					allTest = false
				}
			}
		}
		if anyCaller && allTest {
			leaf := leafName(chains[0][0].Name)
			out.Hint = fmt.Sprintf(testCallersHint, leaf, leaf)
		}
	}
	out.Hint = joinHints(fresh, out.Hint)
	return out, nil
}

// --- get_architecture ---

type GetArchitectureInput struct {
	Repo        string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Scope       string `json:"scope,omitempty" jsonschema:"path prefix"`
	Limit       int    `json:"limit,omitempty" jsonschema:"per list (default 80)"`
	TokenBudget int    `json:"token_budget,omitempty"`
}
type ArchModule struct {
	Repo    string `json:"repo,omitempty"`
	Name    string `json:"name"`
	Files   int    `json:"files"`
	Symbols int    `json:"symbols"`
}
type ModuleDep struct {
	Repo  string `json:"repo,omitempty"`
	From  string `json:"from"`
	To    string `json:"to"`
	Count int    `json:"count"`
}
type GetArchitectureOutput struct {
	Modules     []ArchModule  `json:"modules"`
	Deps        []ModuleDep   `json:"deps,omitempty"`
	ModuleCount int           `json:"module_count"`   // total modules before the limit cap
	DepCount    int           `json:"dep_count"`      // total dependency edges before the limit cap
	Hint        string        `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Sections    []ArchSection `json:"sections,omitempty"`
	Notes       []string      `json:"notes,omitempty"`
	PageInfo
}

// budgetArchitecture delegates to graph.BudgetArchitecture so the CLI (`graph
// arch`) and this handler bound their output identically. See that function for
// the rationale behind the cap.
func budgetArchitecture(arch graph.Architecture, limit int) (mods []graph.Module, deps []graph.ModuleEdge, totalMods, totalDeps int, truncated bool) {
	return graph.BudgetArchitecture(arch, limit)
}

func getArchitecture(ctx context.Context, a *app.App, in GetArchitectureInput) (GetArchitectureOutput, error) {
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return GetArchitectureOutput{}, err
	}
	var out GetArchitectureOutput
	if served {
		out, err = getArchitectureServed(ctx, a, in)
	} else {
		out, err = architectureIn(ctx, t, in)
	}
	if err == nil {
		err = out.fitArchitecture(in.TokenBudget)
	}
	return out, err
}

// Share the response between the most useful modules and dependencies.
// If one list runs out, the rest of the budget goes to the other.
func (out *GetArchitectureOutput) fitArchitecture(budget int) error {
	mods, deps := out.Modules, out.Deps
	return out.fit(out, budget, len(mods)+len(deps), func(n int) {
		nm := min(len(mods), max((n+1)/2, n-len(deps)))
		out.Modules, out.Deps = mods[:nm], deps[:n-nm]
	})
}

func architectureIn(ctx context.Context, t *app.RepoContext, in GetArchitectureInput) (GetArchitectureOutput, error) {
	fresh := ensureFresh(ctx, t)
	arch, err := t.Graph.Architecture(ctx, t.Git.Worktree, in.Scope)
	if err != nil {
		return GetArchitectureOutput{}, err
	}
	mods, deps, totalMods, totalDeps, truncated := budgetArchitecture(arch, in.Limit)
	out := GetArchitectureOutput{
		Modules:     make([]ArchModule, 0, len(mods)),
		ModuleCount: totalMods, DepCount: totalDeps, PageInfo: PageInfo{Truncated: truncated},
		Hint: fresh,
	}
	for _, m := range mods {
		out.Modules = append(out.Modules, ArchModule{Name: m.Name, Files: m.Files, Symbols: m.Symbols})
	}
	for _, d := range deps {
		out.Deps = append(out.Deps, ModuleDep{From: d.From, To: d.To, Count: d.Count})
	}
	return out, nil
}

// --- query_graph ---

type QueryGraphInput struct {
	Repo          string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Kind          string `json:"kind,omitempty"`
	NameContains  string `json:"name_contains,omitempty" jsonschema:"matches name or qualified_name"`
	Path          string `json:"path,omitempty" jsonschema:"exact file path"`
	Language      string `json:"language,omitempty"`
	EdgeKind      string `json:"edge_kind,omitempty" jsonschema:"e.g. calls, imports"`
	EdgeDirection string `json:"edge_direction,omitempty" jsonschema:"out (source) or in (target)"`
	Limit         int    `json:"limit,omitempty"`
	TokenBudget   int    `json:"token_budget,omitempty"`
}
type QueryGraphOutput struct {
	Count int           `json:"count"`
	Nodes []GraphSymbol `json:"nodes"`
	Hint  string        `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Repo  string        `json:"repo,omitempty"`
	Notes []string      `json:"notes,omitempty"`
	PageInfo
}

func queryGraph(ctx context.Context, a *app.App, in QueryGraphInput) (QueryGraphOutput, error) {
	in.Limit = rowLimit(in.Limit, graph.DefaultListLimit, in.TokenBudget)
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return QueryGraphOutput{}, err
	}
	spec := querySpec(in)
	var out QueryGraphOutput
	if served {
		out, err = queryGraphServed(ctx, a, in, spec)
	} else {
		out, err = queryIn(ctx, t, spec, ensureFresh(ctx, t))
	}
	if err == nil {
		err = fitRows(&out, &out.PageInfo, &out.Nodes, &out.Count, in.TokenBudget)
	}
	return out, err
}

func querySpec(in QueryGraphInput) graph.QuerySpec {
	spec := graph.QuerySpec{Kind: in.Kind, NameLike: in.NameContains, Path: in.Path, Language: in.Language, Limit: in.Limit}
	if in.EdgeKind != "" {
		spec.Edge = &graph.EdgeFilter{Kind: in.EdgeKind, Direction: in.EdgeDirection}
	}
	return spec
}

func queryIn(ctx context.Context, t *app.RepoContext, spec graph.QuerySpec, fresh string) (QueryGraphOutput, error) {
	limit := spec.Limit
	spec.Limit++
	nodes, err := t.Graph.Query(ctx, t.Git.Worktree, spec)
	if err != nil {
		return QueryGraphOutput{}, err
	}
	out := queryOut(nodes[:min(len(nodes), limit)], fresh)
	out.Truncated = len(nodes) > limit
	return out, nil
}

func queryOut(nodes []graph.QueryNode, fresh string) QueryGraphOutput {
	out := QueryGraphOutput{Count: len(nodes), Nodes: make([]GraphSymbol, 0, len(nodes)), Hint: fresh}
	for _, n := range nodes {
		name, qual := canonicalIdentifier(n.Name, n.QualifiedName)
		out.Nodes = append(out.Nodes, GraphSymbol{
			Name: name, QualifiedName: qual, Kind: n.Kind, Path: n.Path, Signature: n.Signature, Line: n.Line,
		})
	}
	return out
}

// --- search_content ---

type SearchContentInput struct {
	Repo        string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Pattern     string `json:"pattern" jsonschema:"literal substring or RE2 with regex=true"`
	Regex       bool   `json:"regex,omitempty"`
	IgnoreCase  bool   `json:"ignore_case,omitempty"`
	PathGlob    string `json:"path_glob,omitempty" jsonschema:"e.g. src/**. Without / matches basename"`
	Language    string `json:"language,omitempty" jsonschema:"indexed code only if set"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 50"`
	MaxPerFile  int    `json:"max_per_file,omitempty" jsonschema:"default 5"`
	Offset      int    `json:"offset,omitempty" jsonschema:"matches to skip"`
	TokenBudget int    `json:"token_budget,omitempty"`
}
type ContentMatch struct {
	Repo   string `json:"repo,omitempty"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Text   string `json:"text"`
	Scope  string `json:"scope,omitempty"`  // parent of a configuration key
	Symbol string `json:"symbol,omitempty"` // enclosing definition's qualified name
	Kind   string `json:"kind,omitempty"`   // enclosing definition's kind
}
type SearchContentOutput struct {
	Count   int            `json:"count"` // matches returned in this page
	Total   int            `json:"total"` // every matching line, both caps ignored
	Matches []ContentMatch `json:"matches"`
	// PerFileCapped indicates that max_per_file withheld some matches.
	PerFileCapped bool     `json:"per_file_capped,omitempty"`
	Hint          string   `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Notes         []string `json:"notes,omitempty"`
	PageInfo
}

func searchContent(ctx context.Context, a *app.App, in SearchContentInput) (SearchContentOutput, error) {
	budget, err := tokenBudget(in.TokenBudget, defaultPageBudget)
	if err != nil {
		return SearchContentOutput{}, err
	}
	in.Limit = rowLimit(in.Limit, graph.DefaultContentLimit, budget)
	out, err := searchContentPage(ctx, a, in)
	if err == nil {
		err = fitRows(&out, &out.PageInfo, &out.Matches, &out.Count, in.TokenBudget)
	}
	return out, err
}

func searchContentPage(ctx context.Context, a *app.App, in SearchContentInput) (SearchContentOutput, error) {
	if in.Repo == "" && a.CodelessWithRepos() {
		return searchContentServed(ctx, a, in)
	}
	t, err := repoTarget(a, in.Repo)
	if err != nil {
		return SearchContentOutput{}, err
	}
	fresh := ensureFresh(ctx, t)
	res, meta, err := t.Graph.SearchContentWithMeta(ctx, t.Git.Worktree, in.Pattern, graph.ContentSearchOpts{
		Regex: in.Regex, IgnoreCase: in.IgnoreCase, PathGlob: in.PathGlob,
		Language: in.Language, Limit: in.Limit, MaxPerFile: in.MaxPerFile, Offset: in.Offset,
	})
	if err != nil {
		return SearchContentOutput{}, err
	}
	out := SearchContentOutput{
		Count: len(res), Total: meta.Total, PageInfo: PageInfo{Truncated: meta.Truncated}, PerFileCapped: meta.PerFileCapped,
		Matches: make([]ContentMatch, 0, len(res)), Hint: fresh,
	}
	if warning := meta.ReadWarning(); warning != "" {
		out.Notes = append(out.Notes, warning)
	}
	for _, m := range res {
		out.Matches = append(out.Matches, ContentMatch{
			Path: m.Path, Line: m.Line, Text: m.Text, Symbol: m.Symbol, Kind: m.Kind,
		})
	}
	return out, nil
}

// --- get_code_snippet ---

type GetCodeSnippetInput struct {
	Repo        string   `json:"repo,omitempty" jsonschema:"served repo name or path"`
	File        string   `json:"file,omitempty" jsonschema:"optional repo-relative path"`
	Symbol      string   `json:"symbol,omitempty" jsonschema:"bare name, qualified name, Type.Method suffix or ref"`
	Symbols     []string `json:"symbols,omitempty" jsonschema:"up to 10 symbols in order. Extras in skipped"`
	TokenBudget int      `json:"token_budget,omitempty"`
	Cursor      string   `json:"cursor,omitempty" jsonschema:"next_cursor from a single-symbol result"`
}
type SnippetCandidate struct {
	Ref           string `json:"ref,omitempty"`
	Path          string `json:"path"`
	StartLine     int    `json:"start_line"`
	Kind          string `json:"kind,omitempty"`
	QualifiedName string `json:"qualified_name,omitempty"`
}
type GetCodeSnippetOutput struct {
	PageInfo
	NextCursor    string `json:"next_cursor,omitempty"`
	usage         graph.SnippetUsage
	Found         bool   `json:"found"`
	Path          string `json:"path,omitempty"` // repo-relative file of the returned definition
	StartLine     int    `json:"start_line,omitempty"`
	EndLine       int    `json:"end_line,omitempty"`
	QualifiedName string `json:"qualified_name,omitempty"`
	Snippet       string `json:"snippet,omitempty"`
	// Candidates disambiguate a name, even within a single file.
	Candidates []SnippetCandidate `json:"candidates,omitempty"`
	// Snippets holds the per-symbol results of a batch (`symbols`) call, in input
	// order; the top-level fields above stay zero. Skipped lists symbols outside
	// the batch or token cap. Fetch those individually.
	Snippets []BatchSnippet  `json:"snippets,omitempty"`
	Skipped  []string        `json:"skipped,omitempty"`
	Hint     string          `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Repo     string          `json:"repo,omitempty"`
	Repos    []string        `json:"repos,omitempty"`
	Files    []FileCandidate `json:"files,omitempty"`
	Notes    []string        `json:"notes,omitempty"`
}
type BatchSnippet struct {
	usage         graph.SnippetUsage
	Truncated     bool               `json:"truncated,omitempty"`
	Repo          string             `json:"repo,omitempty"`
	Symbol        string             `json:"symbol"` // as requested
	Found         bool               `json:"found"`
	Path          string             `json:"path,omitempty"`
	StartLine     int                `json:"start_line,omitempty"`
	EndLine       int                `json:"end_line,omitempty"`
	QualifiedName string             `json:"qualified_name,omitempty"`
	Snippet       string             `json:"snippet,omitempty"`
	Candidates    []SnippetCandidate `json:"candidates,omitempty"`
	Repos         []string           `json:"repos,omitempty"`
	Files         []FileCandidate    `json:"files,omitempty"`
	Hint          string             `json:"hint,omitempty"`
}

type FileCandidate struct {
	Repo string `json:"repo"`
	Path string `json:"path"`
}

type RepoSuggestion struct {
	Repo   string `json:"repo"`
	Symbol string `json:"symbol"`
}

type ArchSection struct {
	Repo        string `json:"repo"`
	ModuleCount int    `json:"module_count"`
	DepCount    int    `json:"dep_count"`
	Note        string `json:"note,omitempty"`
}

type DeltaSection struct {
	Repo       string `json:"repo"`
	BaselineAt string `json:"baseline_at,omitempty"`
	Total      int    `json:"total"`
	Note       string `json:"note,omitempty"`
}

// maxBatchSnippets caps one batch call so a pathological symbol list cannot blow
// the token budget; overflow is reported in Skipped, never silently dropped.
const maxBatchSnippets = 10

func candidate(c graph.SnippetCandidate) SnippetCandidate {
	return SnippetCandidate{Path: c.Path, StartLine: c.StartLine, Kind: c.Kind, QualifiedName: c.QualifiedName, Ref: c.Ref}
}

// snippetForSymbol is the single-symbol body shared by the scalar and batch
// forms of getCodeSnippet. The freshness hint is the caller's concern: it is
// per-call, not per-symbol, so getCodeSnippet sets it once on the envelope.
func snippetForSymbol(ctx context.Context, t *app.RepoContext, file, symbol string) (GetCodeSnippetOutput, error) {
	r, cands, err := t.Graph.ReadSnippet(ctx, t.Git.Worktree, file, symbol)
	if err != nil {
		return GetCodeSnippetOutput{}, err
	}
	out := GetCodeSnippetOutput{
		Found: r.Found, Path: r.Path, StartLine: r.StartLine, EndLine: r.EndLine,
		QualifiedName: r.QualifiedName, Snippet: r.Snippet, PageInfo: PageInfo{Truncated: r.Truncated}, usage: r.Usage,
	}
	for _, c := range cands {
		out.Candidates = append(out.Candidates, candidate(c))
	}
	return out, nil
}

func getCodeSnippet(ctx context.Context, a *app.App, in GetCodeSnippetInput) (GetCodeSnippetOutput, error) {
	budget, err := tokenBudget(in.TokenBudget, defaultSnippetBudget)
	if err != nil {
		return GetCodeSnippetOutput{}, err
	}
	if in.Cursor != "" && len(in.Symbols) > 0 {
		return GetCodeSnippetOutput{}, fmt.Errorf("cursor requires a single symbol")
	}
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return GetCodeSnippetOutput{}, err
	}
	var out GetCodeSnippetOutput
	if served {
		out, err = getCodeSnippetServed(ctx, a, in)
	} else {
		out, err = getCodeSnippetIn(ctx, t, in, ensureFresh(ctx, t))
	}
	if err != nil {
		return GetCodeSnippetOutput{}, err
	}
	if err := out.fitSnippet(in, budget); err != nil {
		return GetCodeSnippetOutput{}, err
	}
	used := []graph.SnippetUsage{out.usage}
	out.usage = graph.SnippetUsage{}
	for i := range out.Snippets {
		used = append(used, out.Snippets[i].usage)
		out.Snippets[i].usage = graph.SnippetUsage{}
	}
	if in.Cursor == "" {
		graph.RecordSnippets(ctx, used...)
	}
	return out, nil
}

func getCodeSnippetIn(ctx context.Context, t *app.RepoContext, in GetCodeSnippetInput, fresh string) (GetCodeSnippetOutput, error) {
	if len(in.Symbols) > 0 {
		var out GetCodeSnippetOutput
		batch := in.Symbols
		if len(batch) > maxBatchSnippets {
			out.Skipped = batch[maxBatchSnippets:]
			batch = batch[:maxBatchSnippets]
		}
		for _, sym := range batch {
			one, err := snippetForSymbol(ctx, t, in.File, sym)
			if err != nil {
				return GetCodeSnippetOutput{}, err
			}
			out.Snippets = append(out.Snippets, BatchSnippet{
				Symbol: sym, Found: one.Found, Path: one.Path,
				StartLine: one.StartLine, EndLine: one.EndLine,
				QualifiedName: one.QualifiedName, Snippet: one.Snippet,
				Candidates: one.Candidates, Truncated: one.Truncated, usage: one.usage,
			})
		}
		out.Hint = fresh
		return out, nil
	}
	if in.Symbol == "" {
		return GetCodeSnippetOutput{}, fmt.Errorf("pass symbol (one) or symbols (batch)")
	}
	out, err := snippetForSymbol(ctx, t, in.File, in.Symbol)
	if err != nil {
		return GetCodeSnippetOutput{}, err
	}
	out.Hint = fresh
	return out, nil
}

// --- get_file_outline ---

type GetFileOutlineInput struct {
	Offset      int    `json:"offset,omitempty"`
	Repo        string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	File        string `json:"file" jsonschema:"repo-relative path"`
	TokenBudget int    `json:"token_budget,omitempty"`
}
type OutlineSym struct {
	Name          string `json:"name,omitempty"`
	QualifiedName string `json:"qualified_name,omitempty"`
	Kind          string `json:"kind"`
	Parent        string `json:"parent,omitempty"`    // enclosing symbol's name, when nested
	Signature     string `json:"signature,omitempty"` // one-line declaration, when known
	StartLine     int    `json:"start_line"`
	EndLine       int    `json:"end_line,omitempty"`
}
type GetFileOutlineOutput struct {
	Count   int             `json:"count"`
	Symbols []OutlineSym    `json:"symbols"`
	Hint    string          `json:"hint,omitempty"`
	Repo    string          `json:"repo,omitempty"`
	Files   []FileCandidate `json:"files,omitempty"`
	Notes   []string        `json:"notes,omitempty"`
	PageInfo
}

// outlineMissHint distinguishes "file genuinely has no symbols" from the common
// mistake of passing an absolute or mismatched path: the graph keys files by their
// repo-relative path, so an absolute path or a wrong prefix silently returns none.
const outlineMissHint = "No symbols. The file may be unindexed, or `file` may not match the indexed repo-relative path (pass a path relative to the repo root, e.g. src/Foo/Bar.cs — not an absolute path)."

func getFileOutline(ctx context.Context, a *app.App, in GetFileOutlineInput) (GetFileOutlineOutput, error) {
	if in.Offset < 0 {
		return GetFileOutlineOutput{}, fmt.Errorf("offset must be non-negative")
	}
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return GetFileOutlineOutput{}, err
	}
	var out GetFileOutlineOutput
	if served {
		out, err = getFileOutlineServed(ctx, a, in)
	} else {
		out, err = outlineIn(ctx, t, in.File, ensureFresh(ctx, t))
	}
	if err == nil {
		out.Symbols = out.Symbols[min(in.Offset, len(out.Symbols)):]
		out.Count = len(out.Symbols)
		err = fitRows(&out, &out.PageInfo, &out.Symbols, &out.Count, in.TokenBudget)
	}
	return out, err
}

func outlineIn(ctx context.Context, t *app.RepoContext, file, fresh string) (GetFileOutlineOutput, error) {
	syms, err := t.Graph.Outline(ctx, t.Git.Worktree, file)
	if err != nil {
		return GetFileOutlineOutput{}, err
	}
	return outlineOut(syms, fresh), nil
}

func outlineOut(syms []graph.OutlineSymbol, fresh string) GetFileOutlineOutput {
	out := GetFileOutlineOutput{Count: len(syms), Symbols: make([]OutlineSym, 0, len(syms))}
	for _, s := range syms {
		name, qual := canonicalIdentifier(s.Name, s.QualifiedName)
		out.Symbols = append(out.Symbols, OutlineSym{
			Name: name, QualifiedName: qual, Kind: s.Kind,
			Parent: s.ParentName, Signature: s.Signature,
			StartLine: s.StartLine, EndLine: s.EndLine,
		})
	}
	if out.Count == 0 {
		out.Hint = outlineMissHint
	}
	out.Hint = joinHints(fresh, out.Hint)
	return out
}

// --- find_implementations ---

type FindImplementationsInput struct {
	Repo        string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Symbol      string `json:"symbol" jsonschema:"type name, qualified suffix or ref"`
	Direction   string `json:"direction,omitempty" jsonschema:"down (default) or up (supertypes)"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 50"`
	TokenBudget int    `json:"token_budget,omitempty"`
}
type ImplSymbol struct {
	Repo          string `json:"repo,omitempty"`
	Name          string `json:"name,omitempty"`
	QualifiedName string `json:"qualified_name,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Path          string `json:"path,omitempty"`
	Line          int    `json:"line,omitempty"`
	Relation      string `json:"relation"`        // implements | extends
	Match         string `json:"match,omitempty"` // name for unresolved, methods or pointer_methods for Go
}
type FindImplementationsOutput struct {
	Count   int          `json:"count"`
	Results []ImplSymbol `json:"results"`
	Hint    string       `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Notes   []string     `json:"notes,omitempty"`
	PageInfo
}

func implementationSymbol(r graph.SearchResult, repo string) ImplSymbol {
	name, qual := canonicalIdentifier(r.Name, r.QualifiedName)
	return ImplSymbol{
		Repo: repo, Name: name, QualifiedName: qual, Kind: r.Kind,
		Path: r.Path, Line: r.Line, Relation: r.Relation, Match: r.Match,
	}
}

func findImplementations(ctx context.Context, a *app.App, in FindImplementationsInput) (FindImplementationsOutput, error) {
	in.Limit = rowLimit(in.Limit, graph.DefaultListLimit, in.TokenBudget)
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return FindImplementationsOutput{}, err
	}
	var out FindImplementationsOutput
	if served {
		out, err = findImplementationsServed(ctx, a, in)
	} else {
		out, err = implementationsIn(ctx, t, in, ensureFresh(ctx, t))
	}
	if err == nil {
		err = fitRows(&out, &out.PageInfo, &out.Results, &out.Count, in.TokenBudget)
	}
	return out, err
}

func implementationsIn(ctx context.Context, t *app.RepoContext, in FindImplementationsInput, fresh string) (FindImplementationsOutput, error) {
	rels, err := t.Graph.Implementations(ctx, t.Git.Worktree, in.Symbol, in.Direction, in.Limit+1)
	if err != nil {
		return FindImplementationsOutput{}, err
	}
	more := len(rels) > in.Limit
	rels = rels[:min(len(rels), in.Limit)]
	out := FindImplementationsOutput{Count: len(rels), Results: make([]ImplSymbol, 0, len(rels)), Hint: fresh}
	out.Truncated = more
	for _, r := range rels {
		out.Results = append(out.Results, implementationSymbol(r, ""))
	}
	return out, nil
}

// --- find_annotated ---

type FindAnnotatedInput struct {
	Repo        string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Attribute   string `json:"attribute" jsonschema:"as used. C# Attribute suffix optional"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 50"`
	TokenBudget int    `json:"token_budget,omitempty"`
}
type AnnotatedSym struct {
	Repo          string `json:"repo,omitempty"`
	Name          string `json:"name,omitempty"`
	QualifiedName string `json:"qualified_name,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Path          string `json:"path,omitempty"`
	Line          int    `json:"line,omitempty"`
	Attribute     string `json:"attribute"` // the attribute name as written at this use site
}
type FindAnnotatedOutput struct {
	Count   int            `json:"count"`
	Results []AnnotatedSym `json:"results"`
	Hint    string         `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Notes   []string       `json:"notes,omitempty"`
	PageInfo
}

func findAnnotated(ctx context.Context, a *app.App, in FindAnnotatedInput) (FindAnnotatedOutput, error) {
	in.Limit = rowLimit(in.Limit, graph.DefaultListLimit, in.TokenBudget)
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return FindAnnotatedOutput{}, err
	}
	var out FindAnnotatedOutput
	if served {
		out, err = findAnnotatedServed(ctx, a, in)
	} else {
		out, err = annotatedIn(ctx, t, in, ensureFresh(ctx, t))
	}
	if err == nil {
		err = fitRows(&out, &out.PageInfo, &out.Results, &out.Count, in.TokenBudget)
	}
	return out, err
}

func annotatedIn(ctx context.Context, t *app.RepoContext, in FindAnnotatedInput, fresh string) (FindAnnotatedOutput, error) {
	rels, err := t.Graph.Annotated(ctx, t.Git.Worktree, in.Attribute, in.Limit+1)
	if err != nil {
		return FindAnnotatedOutput{}, err
	}
	more := len(rels) > in.Limit
	rels = rels[:min(len(rels), in.Limit)]
	out := FindAnnotatedOutput{Count: len(rels), Results: make([]AnnotatedSym, 0, len(rels)), Hint: fresh}
	out.Truncated = more
	for _, r := range rels {
		name, qual := canonicalIdentifier(r.Name, r.QualifiedName)
		out.Results = append(out.Results, AnnotatedSym{
			Name: name, QualifiedName: qual, Kind: r.Kind,
			Path: r.Path, Line: r.Line, Attribute: r.Attribute,
		})
	}
	return out, nil
}

// --- find_references ---

type FindReferencesInput struct {
	Repo        string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Symbol      string `json:"symbol" jsonschema:"bare, qualified or Type.Method form"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 50"`
	TokenBudget int    `json:"token_budget,omitempty"`
}
type ReferenceOut struct {
	Match  string `json:"match"`
	Repo   string `json:"repo,omitempty"`
	Path   string `json:"path"`
	Line   int    `json:"line"`
	Kind   string `json:"kind"`              // calls|imports|extends|implements|annotates|references|text
	From   string `json:"from,omitempty"`    // enclosing/referencing symbol, "" at file scope
	Text   string `json:"text,omitempty"`    // matching line (text refs only)
	IsTest bool   `json:"is_test,omitempty"` // reference lives in test code
}
type FindReferencesOutput struct {
	// Resolved reports whether the symbol matched any definition. Individual
	// uses can be unresolved name matches or text even when this is true.
	Resolved   bool           `json:"resolved"`
	Count      int            `json:"count"`
	References []ReferenceOut `json:"references"`
	Hint       string         `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Repo       string         `json:"repo,omitempty"`
	Repos      []string       `json:"repos,omitempty"`
	Notes      []string       `json:"notes,omitempty"`
	PageInfo
}

func findReferences(ctx context.Context, a *app.App, in FindReferencesInput) (FindReferencesOutput, error) {
	in.Limit = rowLimit(in.Limit, graph.DefaultListLimit, in.TokenBudget)
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return FindReferencesOutput{}, err
	}
	var out FindReferencesOutput
	if served {
		out, err = findReferencesServed(ctx, a, in)
	} else {
		out, err = referencesIn(ctx, t, in, ensureFresh(ctx, t))
	}
	if err == nil {
		err = fitRows(&out, &out.PageInfo, &out.References, &out.Count, in.TokenBudget)
	}
	return out, err
}

func referencesIn(ctx context.Context, t *app.RepoContext, in FindReferencesInput, fresh string) (FindReferencesOutput, error) {
	refs, meta, err := t.Graph.References(ctx, t.Git.Worktree, in.Symbol, in.Limit)
	if err != nil {
		return FindReferencesOutput{}, err
	}
	out := FindReferencesOutput{
		Resolved: meta.Resolved, Count: len(refs), PageInfo: PageInfo{Truncated: meta.Truncated},
		References: make([]ReferenceOut, 0, len(refs)), Hint: fresh,
	}
	for _, r := range refs {
		out.References = append(out.References, ReferenceOut{
			Path: r.Path, Line: r.Line, Kind: r.Kind,
			From: r.From, Text: r.Text, IsTest: r.IsTest, Match: r.Match,
		})
	}
	return out, nil
}

// --- get_graph_delta ---

type GetGraphDeltaInput struct {
	Repo        string `json:"repo,omitempty" jsonschema:"served repo name or path"`
	Limit       int    `json:"limit,omitempty" jsonschema:"default 50"`
	TokenBudget int    `json:"token_budget,omitempty"`
}
type GraphDeltaEntry struct {
	Repo          string `json:"repo,omitempty"`
	Path          string `json:"path"`
	QualifiedName string `json:"qualified_name"`
	Kind          string `json:"kind"`
	Change        string `json:"change"` // added | removed | changed
}
type GetGraphDeltaOutput struct {
	// BaselineAt is the start of the last session that changed the graph — the
	// same baseline the session-start tier uses. Empty when no prior working
	// session exists (see Note).
	BaselineAt string            `json:"baseline_at,omitempty"`
	Count      int               `json:"count"`
	Total      int               `json:"total"`
	Deltas     []GraphDeltaEntry `json:"deltas"`
	Note       string            `json:"note,omitempty"`
	Hint       string            `json:"hint,omitempty"` // freshness status while a refresh is in flight
	Sections   []DeltaSection    `json:"sections,omitempty"`
	Notes      []string          `json:"notes,omitempty"`
	PageInfo
}

func getGraphDelta(ctx context.Context, a *app.App, in GetGraphDeltaInput) (GetGraphDeltaOutput, error) {
	t, served, err := graphTarget(a, in.Repo)
	if err != nil {
		return GetGraphDeltaOutput{}, err
	}
	var out GetGraphDeltaOutput
	if served {
		out, err = getGraphDeltaServed(ctx, a, in)
	} else {
		out, err = graphDeltaIn(ctx, a, t, in, ensureFresh(ctx, t))
	}
	if err == nil {
		err = fitRows(&out, &out.PageInfo, &out.Deltas, &out.Count, in.TokenBudget)
	}
	return out, err
}

func graphDeltaIn(ctx context.Context, a *app.App, t *app.RepoContext, in GetGraphDeltaInput, fresh string) (GetGraphDeltaOutput, error) {
	r, ok, err := agents.LiveRange(ctx, a, t, in.Limit)
	if err != nil {
		return GetGraphDeltaOutput{}, err
	}
	if !ok {
		return GetGraphDeltaOutput{
			Note: "no prior working session has changed the code graph here — nothing to compare against.",
			Hint: fresh, Deltas: []GraphDeltaEntry{},
		}, nil
	}
	deltas, total := r.Deltas, r.Total
	out := GetGraphDeltaOutput{
		BaselineAt: time.UnixMilli(r.Since).Format(time.RFC3339),
		Count:      len(deltas), Total: total, PageInfo: PageInfo{Truncated: total > len(deltas)},
		Deltas: make([]GraphDeltaEntry, 0, len(deltas)), Hint: fresh,
	}
	for _, d := range deltas {
		out.Deltas = append(out.Deltas, GraphDeltaEntry{
			Path: d.Path, QualifiedName: d.QualifiedName, Kind: d.Kind, Change: d.Change,
		})
	}
	return out, nil
}
