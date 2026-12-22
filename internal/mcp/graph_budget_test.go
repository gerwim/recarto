package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/ledger"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func indexBudgetFile(t *testing.T, a *app.App, src string) {
	t.Helper()
	root := a.Git.Worktree
	if err := os.WriteFile(filepath.Join(root, "store.go"), []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(context.Background(), root, graph.FSSource{Root: root}); err != nil {
		t.Fatal(err)
	}
}

func TestSnippetCursorAndBudget(t *testing.T) {
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	body := "func Large() string { return `" + strings.Repeat("😀π\"<>&\t", 100) + "` }"
	src := "package shop\nfunc Other() {}\n" + body + "\n"
	indexBudgetFile(t, a, src)
	ctx := context.Background()
	cs := connect(t, a)
	call := func(cursor string) GetCodeSnippetOutput {
		t.Helper()
		res, err := cs.CallTool(ctx, &sdk.CallToolParams{
			Name: "get_code_snippet", Arguments: map[string]any{"symbol": "Large", "token_budget": 110, "cursor": cursor},
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.IsError {
			t.Fatal(resultText(res))
		}
		var page GetCodeSnippetOutput
		if err := json.Unmarshal([]byte(res.Content[0].(*sdk.TextContent).Text), &page); err != nil {
			t.Fatal(err)
		}
		checkBudget(t, page, page.BudgetUsed, 110)
		if page.Snippet == "" || !utf8.ValidString(page.Snippet) || page.Truncated != (page.NextCursor != "") {
			t.Fatalf("invalid page: %+v", page)
		}
		return page
	}
	page := call("")
	first := page.NextCursor
	if first == "" {
		t.Fatal("expected a continuation")
	}
	var got strings.Builder
	got.WriteString(page.Snippet)
	for n := 0; page.NextCursor != ""; n++ {
		if n > 60 {
			t.Fatal("cursor did not progress")
		}
		page = call(page.NextCursor)
		got.WriteString(page.Snippet)
	}
	if got.String() != body {
		t.Fatal("pages did not reassemble the exact UTF-8 body")
	}
	saved, err := a.Ledger.Get(ctx, "lifetime", "graph_tokens_saved")
	if want := ledger.EstimateTokens(src) - ledger.EstimateTokens(body); err != nil || saved != int64(want) {
		t.Fatalf("saved = %d, want %d once, error %v", saved, want, err)
	}
	indexBudgetFile(t, a, strings.Replace(src, "π", "λ", 1))
	for _, cursor := range []string{first, "garbage", "x:-1"} {
		if _, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbol: "Large", Cursor: cursor}); err == nil {
			t.Fatalf("accepted stale or invalid cursor %q", cursor)
		}
	}
}

func TestSnippetBatchAccountsOnlyForDeliveredFiles(t *testing.T) {
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	left, right := "func A() {}", "func B() {}"
	src := "package shop\n" + left + "\n" + right + "\nfunc Big() { /*" + strings.Repeat("big", 400) + "*/ }\n"
	indexBudgetFile(t, a, src)
	ctx := context.Background()
	out, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbols: []string{"A", "B", "Big", "Missing"}, TokenBudget: 148})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, out, out.BudgetUsed, 148)
	if !out.Truncated || len(out.Snippets) != 2 || !slices.Equal(out.Skipped, []string{"Big", "Missing"}) {
		t.Fatalf("batch = %+v", out)
	}
	saved, err := a.Ledger.Get(ctx, "lifetime", "graph_tokens_saved")
	want := ledger.EstimateTokens(src) - ledger.EstimateTokens(left) - ledger.EstimateTokens(right)
	if err != nil || saved != int64(want) {
		t.Fatalf("saved = %d, want %d for one file, error %v", saved, want, err)
	}
}

func budgetApp(t *testing.T) *app.App {
	t.Helper()
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	var src strings.Builder
	src.WriteString("package shop\nfunc Core() {}\n")
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&src, "func BuyItem%02d() { Core() }\n", i)
	}
	indexBudgetFile(t, a, src.String())
	return a
}

func TestOutlineBudgetPaging(t *testing.T) {
	a := budgetApp(t)
	ctx := context.Background()
	wide, err := getFileOutline(ctx, a, GetFileOutlineInput{File: "store.go", TokenBudget: 20000})
	if err != nil || wide.Count < 81 || wide.Truncated {
		t.Fatalf("wide outline = %d, %v", wide.Count, err)
	}
	page, err := getFileOutline(ctx, a, GetFileOutlineInput{File: "store.go"})
	if err != nil || !page.Truncated || page.Count < 1 || !slices.Equal(page.Symbols, wide.Symbols[:page.Count]) {
		t.Fatalf("expected a default-budget prefix, got %d: %v", page.Count, err)
	}
	checkBudget(t, page, page.BudgetUsed, defaultPageBudget)
	rest, err := getFileOutline(ctx, a, GetFileOutlineInput{File: "store.go", Offset: page.Count, TokenBudget: 20000})
	if err != nil || rest.Truncated || !slices.Equal(rest.Symbols, wide.Symbols[page.Count:]) {
		t.Fatalf("outline continuation: %+v, %v", rest, err)
	}
}

func TestContentBudgetPaging(t *testing.T) {
	a := budgetApp(t)
	ctx := context.Background()
	in := SearchContentInput{Pattern: "BuyItem", Limit: 12, MaxPerFile: 12, TokenBudget: 120}
	for i := 0; i < 3; i++ {
		out, err := searchContent(ctx, a, in)
		if err != nil || !out.Truncated || !out.PerFileCapped || out.Total != 80 || out.Count == 0 || out.Count != len(out.Matches) {
			t.Fatalf("search result = %+v, %v", out, err)
		}
		checkBudget(t, out, out.BudgetUsed, in.TokenBudget)
		for j, m := range out.Matches {
			if m.Line != in.Offset+j+3 {
				t.Fatalf("overlap or gap at offset %d: %+v", in.Offset, m)
			}
		}
		in.Offset += out.Count
	}
}

func TestGraphBudgetWholeRows(t *testing.T) {
	a := budgetApp(t)
	ctx := context.Background()
	refs, err := findReferences(ctx, a, FindReferencesInput{Symbol: "Core", TokenBudget: 125})
	if err != nil || !refs.Resolved || !refs.Truncated || refs.Count != len(refs.References) || refs.Count == 0 {
		t.Fatalf("find_references = %+v, %v", refs, err)
	}
	checkBudget(t, refs, refs.BudgetUsed, 125)
	chains, err := traceCallPath(ctx, a, TraceCallPathInput{Symbol: "Core", Direction: "callers", TokenBudget: 200})
	if err != nil || !chains.Truncated || len(chains.Chains) == 0 {
		t.Fatalf("trace_call_path = %+v, %v", chains, err)
	}
	for _, chain := range chains.Chains {
		if len(chain) != 2 || chain[1].Symbol != "Core" {
			t.Fatalf("partial chain: %+v", chain)
		}
	}
	checkBudget(t, chains, chains.BudgetUsed, 200)
	if _, err := searchGraph(ctx, a, SearchGraphInput{Query: "BuyItem", TokenBudget: -1}); err == nil {
		t.Fatal("negative budget accepted")
	}
}

func TestServedGraphBudgetAfterMerge(t *testing.T) {
	_, _, _, a := servedGraphFixture(t, true)
	ctx := context.Background()
	out, err := searchContent(ctx, a, SearchContentInput{Pattern: "func", TokenBudget: 130})
	if err != nil || out.Count == 0 || !out.Truncated || out.Matches[0].Repo == "" {
		t.Fatalf("served content: %+v, %v", out, err)
	}
	checkBudget(t, out, out.BudgetUsed, 130)
}

func TestBudgetArchitectureKeepsBothLists(t *testing.T) {
	for _, sizes := range [][2]int{{12, 12}, {0, 12}, {2, 12}, {12, 2}, {12, 0}} {
		out := GetArchitectureOutput{Modules: []ArchModule{}, ModuleCount: sizes[0], DepCount: sizes[1]}
		for i := range sizes[0] {
			out.Modules = append(out.Modules, ArchModule{Name: fmt.Sprintf("module%d", i), Files: i})
		}
		for i := range sizes[1] {
			out.Deps = append(out.Deps, ModuleDep{From: "a", To: "b", Count: i})
		}
		if err := out.fitArchitecture(110); err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, 110)
		if !out.Truncated || out.ModuleCount != sizes[0] || out.DepCount != sizes[1] ||
			(sizes[0] > 0 && len(out.Modules) == 0) || (sizes[1] > 0 && len(out.Deps) == 0) {
			t.Fatalf("incomplete or unbalanced architecture for %v: %+v", sizes, out)
		}
	}
}

func TestStructuredPagesReportOnlyActualOmissions(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := t.Context()
	wt := t.TempDir()
	a.Git.Worktree = wt
	source := `namespace Shop;
interface IJob {}
[Queue] class FirstJob : Vendor.Job, IJob {}
[Queue] class SecondJob : IJob {}
`
	if err := os.WriteFile(filepath.Join(wt, "Jobs.cs"), []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	row, err := searchGraph(ctx, a, SearchGraphInput{Query: "FirstJob", IncludeRefs: true, Limit: 1})
	if err != nil || len(row.Results) != 1 || row.Results[0].Ref == "" {
		t.Fatalf("definition: %+v, %v", row, err)
	}
	up, err := findImplementations(ctx, a, FindImplementationsInput{Symbol: row.Results[0].Ref, Direction: "up"})
	if err != nil || len(up.Results) != 2 || up.Results[0].Relation != "implements" ||
		up.Results[0].Match != "" || up.Results[1].QualifiedName != "Vendor.Job" || up.Results[1].Match != "name" {
		t.Errorf("resolved and external base: %+v %v", up, err)
	}
	down, err := findImplementations(ctx, a, FindImplementationsInput{Symbol: "Vendor.Job"})
	if err != nil || len(down.Results) != 1 || down.Results[0].Match != "name" || down.Results[0].Line != 3 {
		t.Errorf("external subtype: %+v %v", down, err)
	}
	for _, limit := range []int{1, 2, 10} {
		check := func(tool string, count int, truncated bool, err error) {
			t.Helper()
			if err != nil || count != min(2, limit) || truncated != (limit < 2) {
				t.Errorf("%s, limit=%d: count=%d, truncated=%t, err=%v", tool, limit, count, truncated, err)
			}
		}
		q, err := queryGraph(ctx, a, QueryGraphInput{Kind: "class", Limit: limit})
		check("query_graph", q.Count, q.Truncated, err)
		impls, err := findImplementations(ctx, a, FindImplementationsInput{Symbol: "IJob", Limit: limit})
		check("find_implementations", impls.Count, impls.Truncated, err)
		attrs, err := findAnnotated(ctx, a, FindAnnotatedInput{Attribute: "Queue", Limit: limit})
		check("find_annotated", attrs.Count, attrs.Truncated, err)
	}
}

func BenchmarkSnippetBudget(b *testing.B) {
	const budget = 550
	body := strings.Repeat("run(π)\n", 128<<10)
	b.Run("Single", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			out := GetCodeSnippetOutput{Found: true, Path: "worker.go", Snippet: body}
			if err := out.fitBody("", budget, true); err != nil || out.NextCursor == "" {
				b.Fatal(err)
			}
		}
	})
	b.Run("Batch", func(b *testing.B) {
		in := GetCodeSnippetInput{TokenBudget: budget}
		var src []BatchSnippet
		for i := range maxBatchSnippets {
			name := fmt.Sprintf("Run%d", i)
			in.Symbols = append(in.Symbols, name)
			s := body[:len(body)/maxBatchSnippets]
			if i == 0 {
				s = "run()"
			}
			src = append(src, BatchSnippet{Found: true, Symbol: name, Snippet: s})
		}
		b.ReportAllocs()
		for b.Loop() {
			out := GetCodeSnippetOutput{Snippets: src}
			if err := out.fitSnippet(in, budget); err != nil || len(out.Snippets) != 1 || len(out.Skipped) != len(src)-1 {
				b.Fatal(err)
			}
		}
	})
}

func TestLargeSnippetUsesCompatibleCursor(t *testing.T) {
	body := strings.Repeat("a<😀>&\t\"\n", 120_000)
	full := GetCodeSnippetOutput{Found: true, Repo: "shop", Path: "job.go", StartLine: 3, QualifiedName: "App.Start", Snippet: body}
	digest := sha256.Sum256([]byte("shop\x00job.go\x00App.Start\x003\x00" + body))
	want := fmt.Sprintf("%x", digest[:8])
	if full.bodyVersion() != want {
		t.Fatalf("cursor version changed: %q, want %q", full.bodyVersion(), want)
	}
	for _, budget := range []int{92, 111, 200, 550} {
		out := full
		if err := out.fitBody("", budget, true); err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, budget)
		cursor := want + fmt.Sprintf(":%d", len(out.Snippet))
		if !out.Truncated || !utf8.ValidString(out.Snippet) || out.Snippet == "" || out.NextCursor != cursor {
			t.Fatalf("budget %d: invalid cursor or body", budget)
		}
		next := full
		if err := next.fitBody(cursor, budget, true); err != nil {
			t.Fatal(err)
		}
		checkBudget(t, next, next.BudgetUsed, budget)
		if !strings.HasPrefix(body, out.Snippet+next.Snippet) || next.Snippet == "" {
			t.Fatalf("budget %d: split Unicode or skipped content", budget)
		}
	}
}

func TestBatchPreflightReportsTheFullSkippedSuffix(t *testing.T) {
	in := GetCodeSnippetInput{TokenBudget: 200, Symbols: []string{"Small", "Large", "Other", "Excess"}}
	out := GetCodeSnippetOutput{Skipped: in.Symbols[3:], Snippets: []BatchSnippet{
		{Symbol: "Small", Found: true, Snippet: "pass"},
		{Symbol: "Large", Found: true, Snippet: strings.Repeat("x", 1<<20)},
		{Symbol: "Other", Found: true, Snippet: "ok"},
	}}
	if err := out.fitSnippet(in, in.TokenBudget); err != nil {
		t.Fatal(err)
	}
	checkBudget(t, out, out.BudgetUsed, in.TokenBudget)
	if len(out.Snippets) != 1 || !out.Truncated || !slices.Equal(out.Skipped, in.Symbols[1:]) {
		t.Errorf("kept %d, skipped %v, truncated %t", len(out.Snippets), out.Skipped, out.Truncated)
	}
}
