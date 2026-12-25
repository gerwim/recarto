package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/graph"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

func taskApp(t *testing.T) *app.App {
	t.Helper()
	ctx := context.Background()
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	files := map[string]string{
		"checkout.go":      "package shop\nfunc CheckoutOrder() int { return 1 }\nfunc Purchase() int { return CheckoutOrder() }\n",
		"checkout_test.go": "package shop\nfunc TestPurchase() { Purchase() }\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(wt, name), []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if _, err := recordBug(ctx, a, RecordBugInput{ErrorMessage: "Payment duplicated", Fix: "Use an idempotency key", Symbols: []string{"CheckoutOrder"}}); err != nil {
		t.Fatal(err)
	}
	return a
}

func callTaskTool(t *testing.T, cs *sdk.ClientSession, name string, args map[string]any, out any) {
	t.Helper()
	result, err := cs.CallTool(t.Context(), &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("%s: %s", name, resultText(result))
	}
	if len(result.Content) != 1 || result.StructuredContent == nil {
		t.Fatalf("expected one compatible text result and structured content: %+v", result)
	}
	raw, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatal(err)
	}
	if !json.Valid([]byte(result.Content[0].(*sdk.TextContent).Text)) {
		t.Fatal("invalid text fallback")
	}
}

func TestTaskContextAndImpactOverMCP(t *testing.T) {
	cs := connect(t, taskApp(t))

	var got TaskContextOutput
	callTaskTool(t, cs, "get_task_context", map[string]any{"task": "Fix CheckoutOrder", "token_budget": 300}, &got)
	checkBudget(t, got, got.BudgetUsed, 300)
	if len(got.Symbols) != 1 || got.Symbols[0].Snippet != "" || got.Symbols[0].Symbol != "CheckoutOrder" || len(got.Tests) != 1 || got.Tests[0].Symbol != "TestPurchase" || len(got.Memories) != 1 || got.Memories[0].Kind != "bug" || !strings.Contains(got.Memories[0].Fix, "idempotency") {
		t.Fatalf("missing context: %+v", got)
	}
	var withBody TaskContextOutput
	callTaskTool(t, cs, "get_task_context", map[string]any{"task": "Fix CheckoutOrder", "include_snippet": true}, &withBody)
	checkBudget(t, withBody, withBody.BudgetUsed, 550)
	if len(withBody.Symbols) != 1 || withBody.Symbols[0].Snippet != "func CheckoutOrder() int { return 1 }" ||
		len(withBody.Tests) != 1 || len(withBody.Memories) != 1 || withBody.Memories[0].Excerpt != "" || withBody.Memories[0].Fix != "Use an idempotency key" {
		t.Fatalf("expected one complete targeted answer: %+v", withBody)
	}
	var callers TaskContextOutput
	callTaskTool(t, cs, "get_task_context", map[string]any{"task": "Who calls CheckoutOrder?"}, &callers)
	checkBudget(t, callers, callers.BudgetUsed, 550)
	if len(callers.Calls) != 1 || callers.Calls[0].Caller != "Purchase" || callers.Calls[0].Callee != "CheckoutOrder" || len(callers.Memories) != 1 {
		t.Errorf("missing direct call or related fix: %+v", callers)
	}
	var impact AnalyzeImpactOutput
	callTaskTool(t, cs, "analyze_impact", map[string]any{"symbol": got.Symbols[0].Symbol}, &impact)
	checkBudget(t, impact, impact.BudgetUsed, 800)
	if !impact.Found || len(impact.Uses) != 1 || impact.Uses[0].Symbol != "Purchase" || len(impact.Tests) != 1 || impact.Tests[0].Via != "Purchase" || impact.Tests[0].Depth != 2 {
		t.Fatalf("impact: %+v", impact)
	}
}

func TestTaskContextBudgetsAndFeatureIsolation(t *testing.T) {
	a := taskApp(t)
	ctx := context.Background()
	for _, n := range []int{32, 51, 60, 101, 179, 300, 550} {
		got, err := GetTaskContext(ctx, a, TaskContextInput{Task: "Fix CheckoutOrder", TokenBudget: n})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, got, got.BudgetUsed, n)
		if n <= 60 && !got.Truncated {
			t.Errorf("n=%d: missing truncation: %+v", n, got)
		}
		impact, err := AnalyzeImpact(ctx, a, AnalyzeImpactInput{Symbol: "CheckoutOrder", TokenBudget: n})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, impact, impact.BudgetUsed, n)
		if n <= 60 && !impact.Truncated {
			t.Errorf("n=%d: missing impact truncation: %+v", n, impact)
		}
	}
	a.Features = features.Set{features.MemoryTools: false}
	got, err := GetTaskContext(ctx, a, TaskContextInput{Task: "CheckoutOrder"})
	if err != nil || len(got.Memories) != 0 || len(got.Symbols) == 0 {
		t.Fatalf("memory disabled: %+v %v", got, err)
	}
	for _, task := range []string{"", "  ", strings.Repeat("X", 2049), "CheckoutOrder https://person:veryprivatepass123@internal.corp"} {
		if _, err := GetTaskContext(ctx, a, TaskContextInput{Task: task}); err == nil || strings.Contains(err.Error(), "veryprivate") {
			t.Errorf("invalid input should fail safely: %v", err)
		}
	}
}

func TestTaskContextAndImpactFromCodeLessFolder(t *testing.T) {
	_, _, _, a := servedGraphFixture(t, true)
	ctx := context.Background()
	for _, repo := range []string{"recarto", "second"} {
		if _, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "decision", Repo: repo, Title: "TryLockFile " + repo, Body: "Use TryLockFile in " + repo, Symbols: []string{"TryLockFile"}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "preference", Scope: scopeWorkspace, Title: "TryLockFile", Body: "TryLockFile is preferred across projects"}); err != nil {
		t.Fatal(err)
	}
	out, err := GetTaskContext(ctx, a, TaskContextInput{Task: "TryLockFile", TokenBudget: 900})
	if err != nil || len(out.Symbols) != 2 || out.Symbols[0].Repo == out.Symbols[1].Repo || len(out.Memories) != 3 {
		t.Fatalf("served context: %+v %v", out, err)
	}
	one, err := GetTaskContext(ctx, a, TaskContextInput{Task: "TryLockFile", Repo: "second"})
	if err != nil || len(one.Symbols) != 1 || one.Symbols[0].Repo != "second" || len(one.Memories) != 2 {
		t.Fatalf("scoped context: %+v %v", one, err)
	}
	for _, m := range one.Memories {
		if m.Repo != "second" && m.Scope != scopeWorkspace {
			t.Fatalf("other repo memory leaked: %+v", m)
		}
	}
	impact, err := AnalyzeImpact(ctx, a, AnalyzeImpactInput{Symbol: "TryLockFile"})
	if err != nil || impact.Found || len(impact.Repos) != 2 {
		t.Fatalf("ambiguous owner: %+v %v", impact, err)
	}
	search, err := searchGraph(ctx, a, SearchGraphInput{Query: "TryLockFile", IncludeRefs: true})
	if err != nil || len(search.Results) < 2 {
		t.Fatalf("search: %+v %v", search, err)
	}
	for _, r := range search.Results[:2] {
		snip, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbol: r.Ref})
		if err != nil || !snip.Found || snip.Repo != r.Repo {
			t.Fatalf("ref routed to wrong repo: %+v %v", snip, err)
		}
		impact, err = AnalyzeImpact(ctx, a, AnalyzeImpactInput{Symbol: r.Ref})
		if err != nil || !impact.Found || impact.Repo != r.Repo {
			t.Fatalf("impact routed to wrong repo: %+v %v", impact, err)
		}
	}
}

func TestTaskPrioritizesNamedMethodAndRelatedMemories(t *testing.T) {
	a := taskApp(t)
	ctx := context.Background()
	indexBudgetFile(t, a, "package shop\nfunc A(){}\nfunc B(){}\nfunc C(){}\nfunc D(){}\nfunc E(){}\nfunc CloseCart(){}\n")
	if _, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "do_not_repeat", Title: "Database setup", Body: "Avoid migration version collisions", Pinned: true}); err != nil {
		t.Fatal(err)
	}
	out, err := GetTaskContext(ctx, a, TaskContextInput{Task: "Change CloseCart() in store.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Symbols) != 1 || out.Symbols[0].Symbol != "CloseCart" || len(out.Memories) != 0 {
		t.Fatalf("expected named definition first, without unrelated pins: %+v", out)
	}
}

func TestTaskContextOmitsOversizedBody(t *testing.T) {
	a := taskApp(t)
	indexBudgetFile(t, a, "package shop\nfunc OpenStore() { /*"+strings.Repeat("x", 4096)+"*/ }\n")
	got, err := GetTaskContext(context.Background(), a, TaskContextInput{Task: "OpenStore", IncludeSnippet: true, TokenBudget: 150})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, got, got.BudgetUsed, 150)
	if !got.Truncated || len(got.Symbols) != 1 || got.Symbols[0].Snippet != "" {
		t.Fatalf("large body should be omitted: %+v", got)
	}
}

func TestTaskContextFindsCodeAndHistoryFromAQuestion(t *testing.T) {
	a := taskApp(t)
	ctx := t.Context()
	indexBudgetFile(t, a, `package shop
// Prevents duplicate charges when a customer submits an order twice.
func Guard() bool { return true }
func CustomerAddress() string { return "" }
`)
	if _, err := recordBug(ctx, a, RecordBugInput{ErrorMessage: "Transaction race", Fix: "Acquire the lease first", Symbols: []string{"Guard"}}); err != nil {
		t.Fatal(err)
	}
	out, err := GetTaskContext(ctx, a, TaskContextInput{Task: "How do we prevent duplicate charges when customers submit an order twice?", IncludeSnippet: true})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, out, out.BudgetUsed, 550)
	if len(out.Symbols) == 0 || out.Symbols[0].Symbol != "Guard" || !strings.Contains(out.Symbols[0].Snippet, "return true") {
		t.Fatalf("missing definition: %+v", out.Symbols)
	}
	if len(out.Memories) == 0 || out.Memories[0].Fix != "Acquire the lease first" {
		t.Fatalf("missing symbol-linked bug: %+v", out.Memories)
	}
}

func TestTaskRanksWithinExplicitFile(t *testing.T) {
	a := taskApp(t)
	other := []byte("package shop\nfunc ReleaseExpiredShoppingCarts(){}\n")
	if err := os.WriteFile(filepath.Join(a.Git.Worktree, "other.go"), other, 0o644); err != nil {
		t.Fatal(err)
	}
	indexBudgetFile(t, a, `package shop
func A(){}
func B(){}
func C(){}
func D(){}
func E(){}
func F(){}
func G(){}
// Releases expired shopping carts and their reserved inventory.
func Clean(){ release() }
`)
	ctx := t.Context()
	got, err := GetTaskContext(ctx, a, TaskContextInput{Task: "Where does store.go release expired shopping carts?", IncludeSnippet: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Symbols) == 0 || got.Symbols[0].Symbol != "Clean" || !strings.Contains(got.Symbols[0].Snippet, "release()") {
		t.Fatalf("missed a relevant declaration after the first page: %+v", got)
	}
	for _, s := range got.Symbols {
		if s.Path != "store.go" {
			t.Errorf("unrequested file: %+v", s)
		}
	}
	got, err = GetTaskContext(ctx, a, TaskContextInput{Task: "store.go", IncludeSnippet: true})
	if err != nil || len(got.Symbols) != taskSymbolLimit || !got.Truncated || got.Symbols[0].Symbol != "A" || got.Symbols[0].Snippet != "" || len(got.Notes) == 0 {
		t.Errorf("file-only request = %+v, %v", got, err)
	}
}

func TestTaskExactAnchorExcludesAdjacentMemories(t *testing.T) {
	a := taskApp(t)
	indexBudgetFile(t, a, `package shop
func ReserveProduct() {}
func CaptureFunds() {}
`)
	if _, err := recordBug(t.Context(), a, RecordBugInput{ErrorMessage: "Wrong warehouse", Fix: "Validate inventory", Symbols: []string{"ReserveProduct"}}); err != nil {
		t.Fatal(err)
	}
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Review CaptureFunds in store.go"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Symbols) != 1 || got.Symbols[0].Symbol != "CaptureFunds" || len(got.Memories) != 0 {
		t.Fatalf("neighbouring definitions leaked into a precise task: %+v", got)
	}
}

func TestTaskFileSelectsOneOwner(t *testing.T) {
	a := taskApp(t)
	alt := []byte("package other\nfunc ReserveStock() int { return 1 }\n")
	if err := os.WriteFile(filepath.Join(a.Git.Worktree, "other.go"), alt, 0o644); err != nil {
		t.Fatal(err)
	}
	indexBudgetFile(t, a, "package shop\nfunc ReserveStock() int { return 2 }\n")
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Fix ReserveStock in store.go", IncludeSnippet: true})
	if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Path != "store.go" || !strings.Contains(got.Symbols[0].Snippet, "return 2") {
		t.Fatalf("wrong owner: %+v, %v", got, err)
	}
}

func TestTaskWithBugOmitsUnrelatedPin(t *testing.T) {
	t.Setenv("RECARTO_RECALL_FLOOR", "1")
	t.Setenv("RECARTO_SEMANTIC", "1")
	a := taskApp(t)
	if _, err := recordMemory(t.Context(), a, RecordMemoryInput{Kind: "do_not_repeat", Title: "Bookcase layout", Body: "Keep botanical specimens grouped by genus", Pinned: true}); err != nil {
		t.Fatal(err)
	}
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Fix CheckoutOrder"})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Memories) != 1 || out.Memories[0].Kind != "bug" {
		t.Errorf("a structural match should not admit an unrelated pin: %+v", out.Memories)
	}
}

func TestTaskContextSeparatesOverloadsOnTheSameLine(t *testing.T) {
	a := taskApp(t)
	ctx := t.Context()
	code := []byte(`namespace App;
class Currency {
    public string Format(int units) { return "whole"; } public string Format(decimal amount) => "fraction";
}
`)
	if err := os.WriteFile(filepath.Join(a.Git.Worktree, "Currency.cs"), code, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(ctx, a.Git.Worktree, graph.FSSource{Root: a.Git.Worktree}); err != nil {
		t.Fatal(err)
	}
	got, err := GetTaskContext(ctx, a, TaskContextInput{Task: "Check Currency.Format()", IncludeSnippet: true})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, got, got.BudgetUsed, 550)
	if len(got.Symbols) != 2 || len(got.Notes) == 0 || got.Symbols[0].Ref == got.Symbols[1].Ref {
		t.Fatalf("wanted two addressable candidates: %+v", got)
	}
	for _, budget := range []int{32, 64, 96, 128, 180, 240} {
		out, err := GetTaskContext(ctx, a, TaskContextInput{Task: "Check Currency.Format()", IncludeSnippet: true, TokenBudget: budget})
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		checkBudget(t, out, out.BudgetUsed, budget)
		for _, sym := range out.Symbols {
			if sym.Ref == "" || sym.Snippet != "" || !out.Truncated {
				t.Errorf("budget %d: expected only addressable alternatives, got %+v", budget, out)
			}
		}
	}
	for i, word := range []string{"whole", "fraction"} {
		s := got.Symbols[i]
		if s.Line != 3 || s.Symbol != "App.Currency.Format" || s.Ref == "" || s.Signature == "" || s.Snippet != "" || strings.Contains(s.Signature, word) {
			t.Errorf("candidate %d: %+v", i, s)
		}
		snip, err := getCodeSnippet(ctx, a, GetCodeSnippetInput{Symbol: s.Ref})
		if err != nil || !snip.Found || !strings.Contains(snip.Snippet, word) {
			t.Errorf("candidate %d body: %+v, %v", i, snip, err)
		}
	}
}

func TestTaskContextRecognizesSimpleBareNames(t *testing.T) {
	a := taskApp(t)
	indexBudgetFile(t, a, `package shop
type Store struct{}
type Archive struct{}
func (Store) Open() {}
func (Archive) Open() {}
func OpenFile() {}
`)
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Open", IncludeSnippet: true})
	if err != nil || len(out.Symbols) != 2 || out.Symbols[0].Ref == "" || out.Symbols[0].Snippet != "" {
		t.Fatalf("two owners: %+v, %v", out, err)
	}
	out, err = GetTaskContext(t.Context(), a, TaskContextInput{Task: "Compare Archive.Open() with Store.Open()", IncludeSnippet: true})
	if err != nil || len(out.Symbols) != 2 || out.Symbols[0].Snippet == "" || out.Symbols[0].Ref != "" {
		t.Fatalf("two explicit targets: %+v, %v", out, err)
	}
}

func TestTaskDoesNotConfuseATypeWithItsConstructor(t *testing.T) {
	a := taskApp(t)
	source := []byte(`namespace App;
public class Invoice { public Invoice() {} }
`)
	if err := os.WriteFile(filepath.Join(a.Git.Worktree, "Invoice.cs"), source, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(t.Context(), a.Git.Worktree, graph.FSSource{Root: a.Git.Worktree}); err != nil {
		t.Fatal(err)
	}
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Invoice", IncludeSnippet: true})
	if err != nil || len(out.Symbols) != 1 || out.Symbols[0].Kind != "class" || out.Symbols[0].Snippet == "" {
		t.Fatalf("type and constructor: %+v, %v", out, err)
	}
}

func TestTaskFiltersConflictingMemoryAnchors(t *testing.T) {
	a := taskApp(t)
	ctx := t.Context()
	other := []byte("package archive\nfunc ReserveStock(){}\n")
	if err := os.WriteFile(filepath.Join(a.Git.Worktree, "archive.go"), other, 0o644); err != nil {
		t.Fatal(err)
	}
	indexBudgetFile(t, a, "package shop\nfunc ReserveStock(){}\nfunc ReleaseStock(){}\n")
	for _, bug := range []RecordBugInput{
		{ErrorMessage: "Historical quantities", Fix: "Filter archived records", File: "archive.go", Symbols: []string{"ReserveStock"}},
		{ErrorMessage: "Negative totals", Fix: "Release pending rows", File: "store.go", Symbols: []string{"ReleaseStock"}},
		{ErrorMessage: "Concurrent allocations", Fix: "Lock rows before booking", File: "store.go", Symbols: []string{"ReserveStock"}},
		{ErrorMessage: "Boot timeout", Fix: "Initialize at startup", File: "store.go"},
	} {
		if _, err := recordBug(ctx, a, bug); err != nil {
			t.Fatal(err)
		}
	}
	out, err := GetTaskContext(ctx, a, TaskContextInput{Task: "Fix ReserveStock in store.go"})
	if err != nil {
		t.Fatal(err)
	}
	fixes := map[string]bool{}
	for _, note := range out.Memories {
		fixes[note.Fix] = true
	}
	if len(out.Memories) != 2 || !fixes["Lock rows before booking"] || !fixes["Initialize at startup"] {
		t.Fatalf("mismatched memory anchors: %+v", out.Memories)
	}
}

func TestBugDiagnosisIsSearchableWithoutChangingTheError(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	ctx := t.Context()
	a := newTestApp(t, "main")
	a.Git.Worktree = t.TempDir()
	indexBudgetFile(t, a, "package shop\nfunc Buy() {}\n")
	const symptom = "Transactions blocked"
	const diagnosis = "InventoryLedgerDeadlock when joining an existing transaction"
	const query = "InventoryLedgerDeadlock"
	bug, err := recordBug(ctx, a, RecordBugInput{ErrorMessage: symptom, RootCause: diagnosis})
	if err != nil {
		t.Fatal(err)
	}
	hits, err := searchBugs(ctx, a, SearchBugsInput{Query: query})
	if err != nil || len(hits.Bugs) != 1 || hits.Bugs[0].ID != bug.ID {
		t.Errorf("search_bugs by diagnosis = %+v, %v", hits, err)
	}
	notes, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: query})
	if err != nil || len(notes.Memories) != 1 || notes.Memories[0].ID != bug.ID {
		t.Errorf("recall by diagnosis = %+v, %v", notes, err)
	}
	task, err := GetTaskContext(ctx, a, TaskContextInput{Task: query})
	if err != nil || len(task.Memories) != 1 || task.Memories[0].ID != bug.ID || task.Memories[0].Excerpt != diagnosis {
		t.Errorf("task by diagnosis = %+v, %v", task, err)
	}
	got, err := getMemory(ctx, a, GetMemoryInput{ID: bug.ID})
	if err != nil || !got.Found || got.Memory.Title != symptom || got.Memory.Body != symptom || got.Memory.RootCause != diagnosis {
		t.Fatalf("stored record = %+v, %v", got.Memory, err)
	}
}

func TestTaskRanksTheQuestionWhenAnIdentifierIsMissing(t *testing.T) {
	a := taskApp(t)
	indexBudgetFile(t, a, `package shop
func RenewPaymentToken() {}
func OpenInventory() {}
func CloudReceipt() {}
`)
	for _, tc := range []struct{ task, want string }{
		{"Which function renews a payment token for OpenCloud?", "RenewPaymentToken"},
		{"Which lunar radar does OpenCloud use to predict eclipses?", ""},
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.task})
		if err != nil {
			t.Fatal(err)
		}
		if tc.want == "" && len(got.Symbols) > 0 || tc.want != "" && (len(got.Symbols) == 0 || got.Symbols[0].Symbol != tc.want) {
			t.Errorf("%q got %+v, want %q", tc.task, got.Symbols, tc.want)
		}
	}
}

func TestTaskDefinitionOnlyAddsTestsWhenRequested(t *testing.T) {
	a := taskApp(t)
	for _, input := range []struct {
		task  string
		tests int
	}{
		{"Where is Purchase defined?", 0},
		{"Show the definition of Purchase. Include tests.", 1},
		{"Fix Purchase()", 1},
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: input.task, IncludeSnippet: true})
		if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Symbol != "Purchase" || !strings.Contains(got.Symbols[0].Snippet, "CheckoutOrder()") || len(got.Tests) != input.tests {
			t.Errorf("%q: got %+v, %v", input.task, got, err)
		}
	}
}
