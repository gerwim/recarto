package mcp

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/agents"
	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/graph"
)

func TestSearchGraphHandler(t *testing.T) {
	a := newTestApp(t, "main") // reuse the existing mcp test helper
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\nfunc Authenticate(){}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := searchGraph(context.Background(), a, SearchGraphInput{Query: "Authenticate"})
	if err != nil {
		t.Fatal(err)
	}
	// name is dropped as the redundant leaf; the canonical identifier is qualified_name.
	if out.Count != 1 || out.Results[0].QualifiedName != "Authenticate" {
		t.Fatalf("searchGraph = %+v, want 1 result Authenticate", out)
	}
}

func TestSearchGraphReturnsSignature(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\nfunc Greet(name string) string { return name }"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := searchGraph(context.Background(), a, SearchGraphInput{Query: "Greet"})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range out.Results {
		if r.QualifiedName == "Greet" && strings.Contains(r.Signature, "func Greet(") {
			found = true
		}
	}
	if !found {
		t.Fatalf("no result carried the Greet signature: %+v", out.Results)
	}
}

func TestSearchContentHandler(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\nfunc Boom(){\n\tpanic(\"unrecoverable failure\")\n}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := searchContent(context.Background(), a, SearchContentInput{Pattern: "unrecoverable failure"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 {
		t.Fatalf("searchContent count = %d, want 1: %+v", out.Count, out.Matches)
	}
	m := out.Matches[0]
	if m.Path != "a.go" || m.Line != 3 || !strings.Contains(m.Symbol, "Boom") {
		t.Fatalf("match = %+v, want a.go:3 inside Boom", m)
	}
}

func TestGetFileOutlineHandler(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\n\nfunc First(){}\n\nfunc Second(x int) int { return x }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := getFileOutline(context.Background(), a, GetFileOutlineInput{File: "a.go"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count < 2 {
		t.Fatalf("outline count = %d, want >= 2: %+v", out.Count, out.Symbols)
	}
	var names []string
	for _, s := range out.Symbols {
		names = append(names, s.QualifiedName)
	}
	if !contains(names, "First") || !contains(names, "Second") {
		t.Fatalf("outline names = %v, want First and Second", names)
	}
	if out.Hint != "" {
		t.Errorf("non-empty outline should carry no hint, got %q", out.Hint)
	}

	// A path that doesn't match the indexed relative path returns the guidance hint.
	miss, err := getFileOutline(context.Background(), a, GetFileOutlineInput{File: filepath.Join(wt, "a.go")})
	if err != nil {
		t.Fatal(err)
	}
	if miss.Count != 0 || miss.Hint == "" {
		t.Errorf("absolute-path outline = %+v, want empty with a hint", miss)
	}
}

// TestSearchContentHandlerReportsTruncation proves the MCP tool surfaces the true
// total and truncation flags so an LLM client knows the page is partial.
func TestSearchContentHandlerReportsTruncation(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\n// hit\n// hit\n// hit\n// hit\n// hit\nfunc A(){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := searchContent(context.Background(), a, SearchContentInput{Pattern: "hit", Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if out.Total != 5 || out.Count != 2 || !out.Truncated {
		t.Fatalf("meta = total %d count %d truncated %v, want 5/2/true", out.Total, out.Count, out.Truncated)
	}
}

// TestTraceCallPathTypeHint proves tracing a type with no call edges returns a
// hint steering to impls/grep instead of a bare empty chain.
func TestTraceCallPathTypeHint(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "f.cs"),
		[]byte("namespace N;\npublic interface IFoo { void Bar(); }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := traceCallPath(context.Background(), a, TraceCallPathInput{Symbol: "IFoo", Direction: "callers"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Hint == "" || !strings.Contains(out.Hint, "find_implementations") {
		t.Fatalf("trace of a type = %+v, want a hint steering to find_implementations", out)
	}
}

// TestTraceCallPathMethodCallersDeadEnd proves that a resolved method whose only
// caller is itself (self-recursion → the caller node is already on the frontier)
// returns a root-only chain with a reference-search hint — not an empty result
// that reads as "symbol not found" and pushes the agent to grep.
func TestTraceCallPathMethodCallersDeadEnd(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "f.cs"),
		[]byte("namespace N;\nclass Svc { public void Loop() { Loop(); } }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := traceCallPath(context.Background(), a, TraceCallPathInput{Symbol: "Loop", Direction: "callers"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Chains) == 0 {
		t.Fatalf("resolved method must return a root-only chain, got empty (reads as 'not found'): %+v", out)
	}
	if len(out.Suggestions) != 0 {
		t.Errorf("resolved method must not emit did-you-mean suggestions, got %v", out.Suggestions)
	}
	if out.Hint == "" || !strings.Contains(out.Hint, "find_references") {
		t.Fatalf("method-callers dead-end = %+v, want a hint steering to find_references", out)
	}
}

// TestTraceCallPathCallersReadInCallsDirection proves the callers chain is
// returned so it reads in the "calls" direction (outer caller first, queried
// symbol last) and carries a legend, so an LLM consuming the structured chains
// does not invert the call direction the way the raw target-first order invites.
func TestTraceCallPathCallersReadInCallsDirection(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "App.cs"),
		[]byte("namespace N;\nclass App {\n  void Outer() { Middle(); }\n  void Middle() { Target(); }\n  void Target() {}\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := traceCallPath(context.Background(), a, TraceCallPathInput{Symbol: "N.App.Target", Direction: "callers"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Legend == "" || !strings.Contains(out.Legend, "calls") {
		t.Errorf("callers output needs a legend describing the calls direction, got %q", out.Legend)
	}
	// Find the multi-hop chain and assert the queried symbol is the LAST hop.
	var multi []TraceHop
	for _, ch := range out.Chains {
		if len(ch) > len(multi) {
			multi = ch
		}
	}
	if len(multi) < 2 {
		t.Fatalf("expected a multi-hop callers chain, got %+v", out.Chains)
	}
	if multi[len(multi)-1].Symbol != "Target" {
		t.Errorf("queried symbol must be the last hop (calls direction); chain = %+v", multi)
	}
	if strings.Contains(out.Hint, "test code") {
		t.Errorf("hint = %q, want no all-test-callers hint for production callers", out.Hint)
	}
}

func contains(ss []string, want string) bool {
	for _, s := range ss {
		if s == want {
			return true
		}
	}
	return false
}

// TestGraphHandlersMapping covers the projection/mapping logic of the other four
// graph tools (trace/architecture/query/snippet), which the engine tests don't.
func TestGraphHandlersMapping(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\nfunc A(){ B() }\nfunc B(){}\ntype T struct{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}

	tr, err := traceCallPath(ctx, a, TraceCallPathInput{Symbol: "A"})
	if err != nil {
		t.Fatal(err)
	}
	foundChain := false
	for _, ch := range tr.Chains {
		if len(ch) >= 2 && ch[0].Symbol == "A" && ch[1].Symbol == "B" {
			foundChain = true
			// B is a unique Go function → name resolution, medium confidence.
			if ch[1].Resolution != "name" || ch[1].Confidence != "medium" {
				t.Errorf("B hop = %+v, want resolution=name confidence=medium", ch[1])
			}
		}
	}
	if !foundChain {
		t.Errorf("traceCallPath chains = %v, want one starting A,B", tr.Chains)
	}

	arch, err := getArchitecture(ctx, a, GetArchitectureInput{})
	if err != nil {
		t.Fatal(err)
	}
	if len(arch.Modules) == 0 {
		t.Errorf("getArchitecture returned no modules")
	}

	q, err := queryGraph(ctx, a, QueryGraphInput{Kind: "type"})
	if err != nil {
		t.Fatal(err)
	}
	if q.Count != 1 || q.Nodes[0].QualifiedName != "T" {
		t.Errorf("queryGraph kind=type = %+v, want [T]", q)
	}

	snip, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{File: "a.go", Symbol: "A"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(snip.Snippet, "func A") {
		t.Errorf("getCodeSnippet = %q, want the A function source", snip.Snippet)
	}
}

// TestGetCodeSnippetBySymbol proves the tool resolves a symbol when File is
// omitted (the common case after a search returns a name) and lists candidates
// when the bare name is ambiguous, so the agent never has to know the path first.
func TestGetCodeSnippetBySymbol(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\n\nfunc Uniq() int { return 7 }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "b.go"),
		[]byte("package q\n\nfunc Dup() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "c.go"),
		[]byte("package r\n\nfunc Dup() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	// Unique name, no File: resolves to the body.
	snip, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbol: "Uniq"})
	if err != nil {
		t.Fatal(err)
	}
	if !snip.Found || !strings.Contains(snip.Snippet, "func Uniq() int") {
		t.Errorf("by-symbol snippet = %+v, want the Uniq body", snip)
	}
	// Ambiguous name, no File: not found, but candidates returned for disambiguation.
	amb, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbol: "Dup"})
	if err != nil {
		t.Fatal(err)
	}
	if amb.Found {
		t.Errorf("ambiguous Dup should not resolve to a single snippet: %+v", amb)
	}
	if len(amb.Candidates) != 2 {
		t.Fatalf("ambiguous Dup candidates = %d, want 2: %+v", len(amb.Candidates), amb.Candidates)
	}
	for _, c := range amb.Candidates {
		pinned, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbol: c.Ref})
		if err != nil || !pinned.Found || pinned.Path != c.Path {
			t.Errorf("candidate ref for %s: %+v %v", c.Path, pinned, err)
		}
	}
	found, err := searchGraph(ctx, a, SearchGraphInput{Query: "Uniq", IncludeRefs: true})
	if err != nil || found.Count == 0 || found.Results[0].Ref == "" {
		t.Fatalf("search refs = %+v, %v", found, err)
	}
	batch, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbols: []string{found.Results[0].Ref, amb.Candidates[1].Ref}})
	if err != nil || len(batch.Snippets) != 2 || batch.Snippets[0].Path != "a.go" || batch.Snippets[1].Path != amb.Candidates[1].Path {
		t.Fatalf("batch refs = %+v, %v", batch, err)
	}

}

func TestSearchGraphCandidateSymbolsAndHint(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.cs"),
		[]byte("namespace App;\nclass PdokAddressLookupService {}\nclass InvoiceService {}"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}

	// candidate_symbols drives a concept query to the right symbol; no hint when found.
	out, err := searchGraph(ctx, a, SearchGraphInput{
		Query:            "convert a street into coordinates",
		CandidateSymbols: []string{"AddressLookup"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range out.Results {
		if r.QualifiedName == "App.PdokAddressLookupService" {
			found = true
		}
	}
	if !found {
		t.Errorf("candidate_symbols search missed PdokAddressLookupService: %+v", out.Results)
	}
	if out.Hint != "" {
		t.Errorf("hint should be empty when results were found, got %q", out.Hint)
	}

	// Empty result + no candidates → hint nudges the agent to supply candidate_symbols.
	miss, err := searchGraph(ctx, a, SearchGraphInput{Query: "zzzznotarealconcept"})
	if err != nil {
		t.Fatal(err)
	}
	if miss.Count != 0 || miss.Hint == "" {
		t.Errorf("expected zero results with a hint, got count=%d hint=%q", miss.Count, miss.Hint)
	}
}

// TestBudgetArchitecture covers the pure budgeting helper that bounds the
// get_architecture payload: it keeps the highest-signal modules (by symbol count)
// and dependency edges (by reference count), reports the pre-cap totals, and flags
// truncation — but preserves name ordering of whatever subset it keeps.
func TestBudgetArchitecture(t *testing.T) {
	var arch graph.Architecture
	for i := 0; i < 150; i++ {
		// Symbols increases with i, so the highest-i modules are the most significant.
		arch.Modules = append(arch.Modules, graph.Module{
			Name: fmt.Sprintf("mod%03d", i), Files: 1, Symbols: i,
		})
	}
	for i := 0; i < 200; i++ {
		arch.Deps = append(arch.Deps, graph.ModuleEdge{
			From: fmt.Sprintf("a%03d", i), To: "x", Count: i,
		})
	}

	mods, deps, totalMods, totalDeps, truncated := budgetArchitecture(arch, 50)
	if totalMods != 150 || totalDeps != 200 {
		t.Fatalf("totals = (%d,%d), want (150,200)", totalMods, totalDeps)
	}
	if !truncated {
		t.Fatal("expected truncated=true")
	}
	if len(mods) != 50 || len(deps) != 50 {
		t.Fatalf("kept (%d,%d), want (50,50)", len(mods), len(deps))
	}
	// Kept modules must be the 50 highest-symbol ones (i=100..149) — none smaller.
	for _, m := range mods {
		if m.Symbols < 100 {
			t.Errorf("kept low-signal module %+v; should have dropped it", m)
		}
	}
	// Kept deps must be the 50 highest-count ones (count 150..199).
	for _, d := range deps {
		if d.Count < 150 {
			t.Errorf("kept low-signal dep %+v; should have dropped it", d)
		}
	}
	// The kept subset is presented in name order, not significance order.
	for i := 1; i < len(mods); i++ {
		if mods[i-1].Name > mods[i].Name {
			t.Errorf("modules not name-sorted: %q before %q", mods[i-1].Name, mods[i].Name)
		}
	}

	// Under the cap: everything kept, nothing truncated.
	small := graph.Architecture{Modules: arch.Modules[:5], Deps: arch.Deps[:5]}
	m2, d2, tm, td, trunc2 := budgetArchitecture(small, 50)
	if trunc2 || len(m2) != 5 || len(d2) != 5 || tm != 5 || td != 5 {
		t.Errorf("small arch: got trunc=%v mods=%d deps=%d totals=(%d,%d)", trunc2, len(m2), len(d2), tm, td)
	}
}

// TestGetArchitectureReportsTotals verifies the handler surfaces pre-cap totals so
// the agent knows the full size even when the payload is budgeted.
func TestGetArchitectureReportsTotals(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\nfunc A(){}\ntype T struct{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := getArchitecture(ctx, a, GetArchitectureInput{})
	if err != nil {
		t.Fatal(err)
	}
	if out.ModuleCount != len(out.Modules) {
		t.Errorf("ModuleCount=%d but returned %d modules (should match when under cap)", out.ModuleCount, len(out.Modules))
	}
	if out.Truncated {
		t.Errorf("tiny repo should not be truncated")
	}
}

// TestCanonicalIdentifier covers the pure projection helper that removes the
// redundant short name from list results: name is always the trailing segment of a
// present qualified_name (verified across go/csharp/ts/tsx/js), so emitting both
// duplicates the leaf on every row. The helper drops name only when it is derivable
// from a non-empty qualified_name, and never leaves a row without any identifier.
func TestCanonicalIdentifier(t *testing.T) {
	cases := []struct {
		name, qualified    string
		wantName, wantQual string
	}{
		// Dotted qualified name: short name is the leaf → dropped.
		{"ExecuteAsync", "HotChocolate.Execution.DefaultRequestExecutor.ExecuteAsync", "", "HotChocolate.Execution.DefaultRequestExecutor.ExecuteAsync"},
		// name == qualified_name (top-level Go func): still redundant → name dropped, qualified kept.
		{"Authenticate", "Authenticate", "", "Authenticate"},
		// name == qualified_name but multi-segment (C# namespace node): exact-equal is still
		// redundant even though the dotted leaf ("Execution") differs from the name.
		{"HotChocolate.Execution", "HotChocolate.Execution", "", "HotChocolate.Execution"},
		// Empty qualified_name: name is the only identifier → kept.
		{"Loner", "", "Loner", ""},
		// name is not the leaf of qualified_name: keep both (defensive; never observed).
		{"Foo", "Bar.Baz", "Foo", "Bar.Baz"},
	}
	for _, c := range cases {
		gotName, gotQual := canonicalIdentifier(c.name, c.qualified)
		if gotName != c.wantName || gotQual != c.wantQual {
			t.Errorf("canonicalIdentifier(%q,%q) = (%q,%q), want (%q,%q)",
				c.name, c.qualified, gotName, gotQual, c.wantName, c.wantQual)
		}
	}
}

// TestSearchGraphOmitsRedundantName proves the handler drops the short name when it
// is the leaf of the qualified_name, keeping the precise (overload-safe) qualified
// identifier the consuming tools accept — so every result row carries one identifier,
// not two copies of the same leaf.
func TestSearchGraphOmitsRedundantName(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.cs"),
		[]byte("namespace App;\nclass PdokAddressLookupService {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := searchGraph(context.Background(), a, SearchGraphInput{Query: "PdokAddressLookupService"})
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, r := range out.Results {
		if r.QualifiedName == "App.PdokAddressLookupService" {
			found = true
			if r.Name != "" {
				t.Errorf("redundant name should be omitted, got Name=%q", r.Name)
			}
		}
	}
	if !found {
		t.Fatalf("missing App.PdokAddressLookupService in results: %+v", out.Results)
	}
}

func TestRoundScore(t *testing.T) {
	cases := map[float64]float64{
		0.05245901639344262:  0.0525,
		0.019047619047619046: 0.019,
		2.0:                  2.0,
		0:                    0,
	}
	for in, want := range cases {
		if got := roundScore(in); got != want {
			t.Errorf("roundScore(%v) = %v, want %v", in, got, want)
		}
	}
}

func TestTraceCallPathSuggestions(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"),
		[]byte("package p\nfunc Greet(name string) string { return name }"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := traceCallPath(context.Background(), a, TraceCallPathInput{Symbol: "Gree"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Chains) != 0 {
		t.Errorf("expected no chains, got %v", out.Chains)
	}
	if len(out.Suggestions) == 0 {
		t.Fatal("expected suggestions for a near-miss symbol")
	}
}

func TestGetCodeSnippetHandlerReturnsPath(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\nfunc Target() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := getCodeSnippet(context.Background(), a, GetCodeSnippetInput{Symbol: "Target"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Found || out.Path != "a.go" {
		t.Fatalf("got found=%v path=%q, want found=true path=a.go", out.Found, out.Path)
	}
}

func TestTraceCallersFlagTestsAndHintWhenAllTest(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\nfunc Target() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "a_test.go"), []byte("package p\nfunc helperTest() { Target() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := traceCallPath(context.Background(), a, TraceCallPathInput{Symbol: "Target", Direction: "callers"})
	if err != nil {
		t.Fatal(err)
	}
	var sawTestCaller bool
	for _, hops := range out.Chains {
		if len(hops) < 2 {
			continue
		}
		if hops[0].Symbol == "helperTest" {
			sawTestCaller = true
			if !hops[0].IsTest {
				t.Error("caller hop in a_test.go not flagged is_test")
			}
			if hops[len(hops)-1].IsTest {
				t.Error("Target (a.go) wrongly flagged is_test")
			}
		}
	}
	if !sawTestCaller {
		t.Fatalf("no caller chain from helperTest in %+v", out.Chains)
	}
	if !strings.Contains(out.Hint, "test code") || !strings.Contains(out.Hint, "find_references") {
		t.Errorf("hint = %q, want all-test-callers steer toward find_references", out.Hint)
	}
}

func TestFindReferencesHandler(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\nfunc Target() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "b.go"), []byte("package p\nfunc Caller() { Target() }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "README.md"), []byte("Target is documented here.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := findReferences(context.Background(), a, FindReferencesInput{Symbol: "Target"})
	if err != nil {
		t.Fatal(err)
	}
	if !out.Resolved {
		t.Error("Resolved = false, want true")
	}
	var call, text bool
	for _, r := range out.References {
		if r.Path == "b.go" && r.Kind == "calls" {
			call = true
		}
		if r.Path == "README.md" && r.Kind == "text" {
			text = true
		}
	}
	if !call || !text {
		t.Fatalf("want a calls ref from b.go and a text ref from README.md, got %+v", out.References)
	}
	if out.Count != len(out.References) {
		t.Errorf("Count = %d, want %d", out.Count, len(out.References))
	}
}

func TestGetCodeSnippetBatch(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\nfunc Alpha() {}\nfunc Beta() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := getCodeSnippet(context.Background(), a, GetCodeSnippetInput{Symbols: []string{"Alpha", "Beta", "NoSuch"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Snippets) != 3 {
		t.Fatalf("got %d batch entries, want 3: %+v", len(out.Snippets), out.Snippets)
	}
	if out.Snippets[0].Symbol != "Alpha" || !out.Snippets[0].Found || out.Snippets[0].Path != "a.go" {
		t.Errorf("entry 0 = %+v, want found Alpha in a.go", out.Snippets[0])
	}
	if !strings.Contains(out.Snippets[1].Snippet, "func Beta()") {
		t.Errorf("entry 1 snippet = %q, want Beta's source", out.Snippets[1].Snippet)
	}
	if out.Snippets[2].Found {
		t.Errorf("entry 2 (NoSuch) reported found")
	}
}

func TestGetCodeSnippetBatchCapReportsSkipped(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	syms := make([]string, 12)
	for i := range syms {
		syms[i] = "Alpha"
	}
	out, err := getCodeSnippet(context.Background(), a, GetCodeSnippetInput{Symbols: syms})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Snippets) != 10 || len(out.Skipped) != 2 {
		t.Fatalf("got %d snippets / %d skipped, want 10 / 2 (no silent caps)", len(out.Snippets), len(out.Skipped))
	}
}

func TestGetCodeSnippetNoSymbolErrors(t *testing.T) {
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	if _, err := getCodeSnippet(context.Background(), a, GetCodeSnippetInput{}); err == nil {
		t.Fatal("empty input should error, not return an empty result")
	}
}

func TestGetGraphDeltaHandler(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	ctx := context.Background()

	// A prior session whose window contains deltas, then a later session.
	now := a.Clock.Now().UnixMilli()
	if _, err := a.Store.DB.ExecContext(ctx,
		`INSERT INTO sessions(id, agent, branch, worktree, started_at, ended_at) VALUES
		 ('prior','claude-code','main',?,?,?), ('current','claude-code','main',?,?,NULL)`,
		wt, now-10_000, now-5_000, wt, now-1_000); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\nfunc A() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	// Reindex with a change whose journal row lands inside the prior session's
	// window by inserting it directly (unit seam: the journal is engine-tested).
	if _, err := a.Store.DB.ExecContext(ctx,
		`INSERT INTO graph_deltas(id, worktree, path, qualified_name, kind, change, at)
		 VALUES ('gd1', ?, 'a.go', 'A', 'function', 'changed', ?)`, wt, now-7_000); err != nil {
		t.Fatal(err)
	}

	out, err := getGraphDelta(ctx, a, GetGraphDeltaInput{})
	if err != nil {
		t.Fatal(err)
	}
	if out.BaselineAt == "" || out.Count != 1 || out.Deltas[0].QualifiedName != "A" || out.Deltas[0].Change != "changed" {
		t.Fatalf("got %+v, want one 'changed' delta for A with a baseline", out)
	}
}

func TestGetGraphDeltaNoBaseline(t *testing.T) {
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	out, err := getGraphDelta(context.Background(), a, GetGraphDeltaInput{})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 0 || out.BaselineAt != "" || out.Note == "" {
		t.Fatalf("no prior working session must return an explanatory note, got %+v", out)
	}
}

func TestSearchContentHandlerOffset(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, "a.go"), []byte("package p\n// needle one\n// needle two\nfunc F() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	out, err := searchContent(context.Background(), a, SearchContentInput{Pattern: "needle", Limit: 1, Offset: 1})
	if err != nil {
		t.Fatal(err)
	}
	if out.Count != 1 || out.Matches[0].Line != 3 {
		t.Fatalf("got %+v, want exactly the second match (line 3)", out.Matches)
	}
}

func TestGetGraphDeltaListsALateChange(t *testing.T) {
	seed := func(t *testing.T, rc *app.RepoContext, now int64) (priorStart, s2Start int64) {
		t.Helper()
		ctx := context.Background()
		priorStart, priorEnd := now-10_000, now-8_000
		s2Start, s2End := now-7_000, now-6_000
		current := now - 1_000
		if _, err := rc.Store.DB.ExecContext(ctx,
			`INSERT INTO sessions(id, agent, branch, worktree, started_at, ended_at, delta_mark) VALUES
			 ('prior','claude-code','main',?,?,?,0),
			 ('S2','claude-code','main',?,?,?,5),
			 ('current','claude-code','main',?,?,NULL,7)`,
			rc.Git.Worktree, priorStart, priorEnd,
			rc.Git.Worktree, s2Start, s2End,
			rc.Git.Worktree, current); err != nil {
			t.Fatal(err)
		}
		rows := []struct {
			id, name string
			at, seq  int64
		}{
			{"x", "X", priorStart + 100, 6}, // written after S2's mark 5: late
			{"y", "Y", s2Start + 100, 7},
			{"z", "Z", priorStart + 200, 4}, // covered by S2's mark 5
			{"w", "W", priorStart + 300, 8}, // written after current's mark: late against S2's
		}
		for _, r := range rows {
			if _, err := rc.Store.DB.ExecContext(ctx,
				`INSERT INTO graph_deltas(id, worktree, path, qualified_name, kind, change, at, seq)
				 VALUES (?, ?, 'a.go', ?, 'function', 'added', ?, ?)`,
				r.id, rc.Git.Worktree, r.name, r.at, r.seq); err != nil {
				t.Fatal(err)
			}
		}
		return priorStart, s2Start
	}
	names := func(out GetGraphDeltaOutput) []string {
		var got []string
		for _, d := range out.Deltas {
			got = append(got, d.QualifiedName)
		}
		slices.Sort(got)
		return got
	}

	t.Run("one repo", func(t *testing.T) {
		a := newTestApp(t, "main")
		wt := t.TempDir()
		a.Git.Worktree = wt
		now := a.Clock.Now().UnixMilli()
		_, s2Start := seed(t, a.AllRepos()[0], now)
		out, err := getGraphDelta(context.Background(), a, GetGraphDeltaInput{})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := names(out), []string{"W", "X", "Y"}; !slices.Equal(got, want) {
			t.Errorf("deltas = %v; want %v", got, want)
		}
		if want := time.UnixMilli(s2Start).Format(time.RFC3339); out.BaselineAt != want {
			t.Errorf("BaselineAt = %q; want S2's start %q", out.BaselineAt, want)
		}
	})

	t.Run("served", func(t *testing.T) {
		_, recarto, _, a := servedGraphFixture(t, true)
		var rr *app.RepoContext
		for _, r := range a.Repos {
			if r.Git.Worktree == recarto {
				rr = r
			}
		}
		if rr == nil {
			t.Fatal("recarto is not served")
		}
		now := a.Clock.Now().UnixMilli()
		_, s2Start := seed(t, rr, now)
		out, err := getGraphDelta(context.Background(), a, GetGraphDeltaInput{})
		if err != nil {
			t.Fatal(err)
		}
		if got, want := names(out), []string{"W", "X", "Y"}; !slices.Equal(got, want) {
			t.Errorf("deltas = %v; want %v", got, want)
		}
		var baseline string
		for _, s := range out.Sections {
			if strings.Contains(s.Repo, "recarto") {
				baseline = s.BaselineAt
			}
		}
		if want := time.UnixMilli(s2Start).Format(time.RFC3339); baseline != want {
			t.Errorf("recarto's BaselineAt = %q; want S2's start %q", baseline, want)
		}
	})
}

func TestGetGraphDeltaCountsTheFolderConversation(t *testing.T) {
	for _, several := range []bool{false, true} {
		name := "one served repo"
		if several {
			name = "two served repos"
		}
		t.Run(name, func(t *testing.T) {
			folder, recarto, second := routeRepos(t)
			clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
			repos := []string{recarto}
			if several {
				repos = append(repos, second)
			}
			a := codelessApp(t, folder, clk, repos...)
			for _, r := range a.Repos {
				indexRepo(t, r)
			}
			var rr *app.RepoContext
			for _, r := range a.Repos {
				if r.Git.Worktree == recarto {
					rr = r
				}
			}
			ctx := context.Background()
			if _, err := agents.Handle(ctx, a, agents.Event{Kind: agents.KindSessionStart,
				Agent: "claude-code", SessionID: "S1"}); err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(recarto, "internal", "one", "agent.go")
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, append(b, []byte("\nfunc LateProbe() {}\n")...), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := rr.Graph.Reconcile(ctx, recarto, graph.FSSource{Root: recarto}); err != nil {
				t.Fatal(err)
			}
			clk.Advance(time.Second)
			if _, err := agents.Handle(ctx, a, agents.Event{Kind: agents.KindSessionStart,
				Agent: "claude-code", SessionID: "S2"}); err != nil {
				t.Fatal(err)
			}
			var s1 int64
			if err := rr.Store.DB.QueryRow(`SELECT started_at FROM sessions WHERE id='S1'`).Scan(&s1); err != nil {
				t.Fatal(err)
			}
			// A busy writer has not written S2's row yet.
			if _, err := rr.Store.DB.Exec(`DELETE FROM sessions WHERE id='S2'`); err != nil {
				t.Fatal(err)
			}
			out, err := getGraphDelta(ctx, a, GetGraphDeltaInput{})
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, d := range out.Deltas {
				if d.QualifiedName == "LateProbe" {
					found = true
				}
			}
			if !found {
				t.Fatalf("the tool does not list S1's change: %+v", out)
			}
			want := time.UnixMilli(s1).Format(time.RFC3339)
			if several {
				var baseline string
				for _, s := range out.Sections {
					if strings.Contains(s.Repo, "recarto") {
						baseline = s.BaselineAt
					}
				}
				if baseline != want {
					t.Errorf("recarto's BaselineAt = %q; want S1's start %q", baseline, want)
				}
			} else if out.BaselineAt != want {
				t.Errorf("BaselineAt = %q; want S1's start %q", out.BaselineAt, want)
			}
		})
	}
}

func TestSearchPageReportsOnlyRealOmissions(t *testing.T) {
	folder, alpha, beta := searchOrderRepos(t)
	a := codelessApp(t, folder, nil, alpha, beta)
	for _, rc := range a.Repos {
		indexRepo(t, rc)
	}
	for _, tc := range []struct {
		repo      string
		available int
	}{{"alpha", 3}, {"beta", 2}, {"", 5}} {
		for _, limit := range []int{1, tc.available, tc.available + 1} {
			out, err := searchGraph(t.Context(), a, SearchGraphInput{Repo: tc.repo, Query: "TestHelper", Limit: limit})
			if err != nil {
				t.Fatal(err)
			}
			if out.Truncated != (limit < tc.available) || out.Count != min(limit, tc.available) || out.Count != len(out.Results) {
				t.Errorf("repo %q, limit %d: %+v", tc.repo, limit, out)
			}
			if limit >= tc.available && out.Hint != "" {
				t.Errorf("unnecessary hint for %q, limit %d: %s", tc.repo, limit, out.Hint)
			}
		}
	}
}

func TestTraceReportsFanoutBeforeBudgeting(t *testing.T) {
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	var src strings.Builder
	src.WriteString("namespace N; class Api { void Full() {} void Over() {}\n")
	for i := range 26 {
		fmt.Fprintf(&src, "void Run%d(){ Over();", i)
		if i < 25 {
			src.WriteString("Full();")
		}
		src.WriteString("}\n")
	}
	src.WriteString("}\n")
	if err := os.WriteFile(filepath.Join(wt, "worker.cs"), []byte(src.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(t.Context(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		symbol string
		more   bool
	}{{"Full", false}, {"Over", true}} {
		out, err := traceCallPath(t.Context(), a, TraceCallPathInput{Symbol: tc.symbol, Direction: "callers", Depth: 1, TokenBudget: 8000})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Chains) != 25 || out.Truncated != tc.more {
			t.Errorf("%s: %d chains, truncated=%t, want 25 and %t", tc.symbol, len(out.Chains), out.Truncated, tc.more)
		}
	}
}

func TestTraceOneOverloadByReference(t *testing.T) {
	a := taskApp(t)
	ctx := t.Context()
	wt := a.Git.Worktree
	src := `namespace Shop;
class Currency {
    int Format(int count) { return Whole(); } int Format(string text) { return Fractional(); }
    int Whole() { return 1; }
    int Fractional() { return 2; }
}
`
	index := func(body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(wt, "Currency.cs"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
	}
	index(src)
	task, err := GetTaskContext(ctx, a, TaskContextInput{Task: "Check Currency.Format()"})
	if err != nil || len(task.Symbols) != 2 {
		t.Fatalf("candidates %+v, %v", task, err)
	}
	for i, want := range []string{"Whole", "Fractional"} {
		ref := task.Symbols[i].Ref
		out, err := traceCallPath(ctx, a, TraceCallPathInput{Symbol: ref, Direction: "callees"})
		if err != nil || len(out.Chains) != 1 || len(out.Chains[0]) != 2 || out.Chains[0][1].Symbol != want || strings.Contains(out.Legend, ref) {
			t.Fatalf("trace for overload %d: %+v, %v", i, out, err)
		}
	}
	index(strings.Replace(src, "return Whole()", "return Whole() + 1", 1))
	if _, err := traceCallPath(ctx, a, TraceCallPathInput{Symbol: task.Symbols[0].Ref}); err == nil || !strings.Contains(err.Error(), "stale") {
		t.Errorf("stale definition selected: %v", err)
	}
}
