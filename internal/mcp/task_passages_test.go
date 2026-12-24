package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

func passageApp(t *testing.T, files map[string]string) *app.App {
	t.Helper()
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	for path, src := range files {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(wt, path)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(wt, path), []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.Graph.Reconcile(t.Context(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestTaskPassageOverMCP(t *testing.T) {
	const guard = "if remaining < 1 && locked {\n\t\treturn \"quota ⌛\"\n\t}"
	code := "package policy\nfunc ChargeAccount(remaining int, locked bool) string {\n\t// " + strings.Repeat("padding ", 300) + "\n\t" + guard + "\n\treturn \"ok\"\n}\n"
	a := passageApp(t, map[string]string{"policy.go": code})
	const question = "When does ChargeAccount return a quota error?"
	cs := connect(t, a)
	var got TaskContextOutput
	callTaskTool(t, cs, "get_task_context", map[string]any{"task": question, "evidence": "passages_v1", "token_budget": 180}, &got)
	checkBudget(t, got, got.BudgetUsed, 180)
	if !got.Truncated || len(got.Symbols) != 1 {
		t.Fatalf("want one excerpt: %+v", got)
	}
	s := got.Symbols[0]
	if s.Snippet != "" || s.Ref == "" || s.Signature == "" || s.Line != 2 || s.StartLine != 4 || s.EndLine < 6 || !strings.Contains(s.Excerpt, guard) || !strings.Contains(code, s.Excerpt) {
		t.Fatalf("not an addressable guarded statement: %+v", s)
	}
	var full GetCodeSnippetOutput
	callTaskTool(t, cs, "get_code_snippet", map[string]any{"symbol": s.Ref}, &full)
	if !full.Found || !strings.Contains(full.Snippet, "padding") || !strings.Contains(full.Snippet, s.Excerpt) {
		t.Errorf("excerpt cannot be continued at %s", s.Ref)
	}
	for _, size := range []int{32, 52, 80, 100, 150, 240, 900} {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: question, Evidence: "passages_v1", TokenBudget: size})
		if err != nil {
			t.Fatalf("budget %d: %v", size, err)
		}
		checkBudget(t, out, out.BudgetUsed, size)
		for _, row := range out.Symbols {
			if row.Excerpt != "" && (!out.Truncated || row.Ref == "" || !strings.Contains(row.Excerpt, guard)) {
				t.Errorf("budget %d produced a broken excerpt %+v", size, row)
			}
			if row.Snippet != "" && !strings.Contains(row.Snippet, "padding") {
				t.Errorf("budget %d produced a partial snippet", size)
			}
		}
	}
}

func TestTaskPassagePreservesAlternatives(t *testing.T) {
	const code = "class Cart { int Price(int n) { return 100; } int Price(string n) { return 0; } }"
	a := passageApp(t, map[string]string{"Cart.cs": code})
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How does Cart.Price() calculate an amount?", Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) != 2 || got.Symbols[0].Ref == got.Symbols[1].Ref || !got.Truncated || len(got.Notes) == 0 {
		t.Fatalf("expected ambiguity: %+v %v", got, err)
	}
	for _, s := range got.Symbols {
		if s.Excerpt != "" || s.Snippet != "" || s.Ref == "" {
			t.Errorf("guessed an overload: %+v", s)
		}
	}
}

func TestTaskPassageExplicitOptIn(t *testing.T) {
	a := taskApp(t)
	for _, in := range []TaskContextInput{
		{Task: "CheckoutOrder", Evidence: "future"},
		{Task: "CheckoutOrder", Evidence: "passages_v1", IncludeSnippet: true},
	} {
		if _, err := GetTaskContext(t.Context(), a, in); err == nil {
			t.Errorf("accepted incompatible options: %+v", in)
		}
	}
	for _, question := range []string{"Who calls CheckoutOrder?", "Who calls MissingCheckout?"} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: question, Evidence: "passages_v1"})
		if err != nil {
			t.Fatal(err)
		}
		if (len(got.Calls) > 0) != strings.Contains(question, "CheckoutOrder") {
			t.Errorf("lost directional answer to %q: %+v", question, got)
		}
		for _, s := range got.Symbols {
			if s.Excerpt != "" || s.Snippet != "" {
				t.Error("substituted source for a call lookup")
			}
		}
	}
}

func TestTaskPassageExplainsOneVisibleHop(t *testing.T) {
	a := passageApp(t, map[string]string{
		"billing.go": "package shop\nfunc BillOrder(n int) int { return applyDiscount(n) }\n",
		"pricing.go": "package shop\nfunc applyDiscount(n int) int { if n > 9 { return rounded(n/2) }; return n }\nfunc rounded(n int) int { return n+1 }\n",
	})
	question := "How does BillOrder apply a discount to the amount?"
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: question, Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) != 2 || len(got.Calls) != 1 {
		t.Fatalf("want two definitions and their call: %+v %v", got, err)
	}
	checkBudget(t, got, got.BudgetUsed, 550)
	edge := got.Calls[0]
	if edge.Caller != "BillOrder" || edge.Callee != "applyDiscount" || edge.Path != "billing.go" || edge.Line != 2 || edge.Confidence == "low" ||
		!strings.Contains(got.Symbols[1].Snippet, "n/2") || got.Symbols[1].Path != "pricing.go" {
		t.Errorf("incorrect evidence: %+v", got)
	}
	for _, task := range []string{"BillOrder", "Where is BillOrder defined?", "In billing.go, " + question} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: "passages_v1"})
		if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Symbol != "BillOrder" || len(got.Calls) != 0 {
			t.Errorf("unnecessary expansion for %q: %+v %v", task, got, err)
		}
	}
	// A live edit invalidates both the old target and any claimed link.
	if err := os.WriteFile(filepath.Join(a.Git.Worktree, "pricing.go"), []byte("package shop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err = GetTaskContext(t.Context(), a, TaskContextInput{Task: question, Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) != 1 || len(got.Calls) != 0 || got.Symbols[0].Symbol != "BillOrder" {
		t.Errorf("used a stale callee: %+v %v", got, err)
	}
}

func TestTaskPassageLabelsRelatedMembersWithoutClaimingACall(t *testing.T) {
	const code = "class Catalog:\n    def attach(self, label):\n        self.labels[label] = True\n    def find_label(self, prefix):\n        return self.labels.get(prefix)\n"
	a := passageApp(t, map[string]string{"catalog.py": code})
	const question = "How does Catalog.attach store labels and how is a label matched by prefix?"
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: question, Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) != 2 || len(got.Calls) != 0 || got.Symbols[1].Symbol != "Catalog.find_label" || got.Symbols[1].Relation != "same_owner" {
		t.Fatalf("related methods are not connected by a call: %+v %v", got, err)
	}
}

func TestTaskPassageExactQuestionsRetainTheirConstraints(t *testing.T) {
	a := taskApp(t)
	for _, prompt := range []string{
		"Where is MissingCheckoutOrder defined?",
		"Show the definition of Purchase in checkout_test.go",
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: prompt, Evidence: "passages_v1"})
		if err != nil || len(got.Symbols)+len(got.Tests)+len(got.Memories) != 0 || len(got.Notes) == 0 {
			t.Errorf("%q substituted a related symbol: %+v, %v", prompt, got, err)
		}
	}
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Show the definition of Purchase. Include tests.", Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Symbol != "Purchase" || len(got.Tests) != 1 || got.Tests[0].Symbol != "TestPurchase" {
		t.Errorf("lost requested test: %+v, %v", got, err)
	}
}

func TestTaskPassageRequiresFreshScope(t *testing.T) {
	a := taskApp(t)
	ctx := t.Context()
	rc := a.AllRepos()[0]
	hits, err := rc.Graph.SymbolsNamed(ctx, rc.Git.Worktree, []string{"Purchase"}, 1)
	if err != nil || len(hits) != 1 {
		t.Fatal("expected an indexed subject", err)
	}
	for _, state := range []graph.FreshState{graph.Refreshing, graph.FirstIndex} {
		// Even when a live hash still agrees, the file may now be ignored.
		repo := repoState{rc: rc, built: state == graph.Refreshing, fresh: graph.Freshness{State: state}}
		pool := passageSeeds([]taskMatch{{repo: repo, source: namedTask, hit: hits[0]}})
		pool.expand(ctx, callsOrMembers, graph.TaskHints{}, "order")
		if err := pool.read(ctx); err != nil || !pool.partial || len(pool.matches) != 1 || pool.sources[0].Definition.Text != "" {
			t.Errorf("%s: expanded or read an unverified scope: %d candidates, partial=%t, %v", state, len(pool.matches), pool.partial, err)
		}
	}
}

func TestTaskScopeExcludesTestsAcrossRoutes(t *testing.T) {
	a := passageApp(t, map[string]string{
		"billing.go":      "package shop\nfunc BillInvoice() string { return \"expired voucher\" }\nfunc Purchase() string { return BillInvoice() }\n",
		"billing_test.go": "package shop\nfunc TestBillInvoice() { if BillInvoice() == \"expired voucher\" { return } }\n",
	})
	ctx := t.Context()
	if _, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Title: "BillInvoice", Body: "BillInvoice fixtures use a fake clock.", Files: []string{"billing_test.go"},
	}); err != nil {
		t.Fatal(err)
	}
	cs := connect(t, a)
	call := func(task, evidence string) TaskContextOutput {
		t.Helper()
		var out TaskContextOutput
		callTaskTool(t, cs, "get_task_context", map[string]any{"task": task, "evidence": evidence}, &out)
		checkBudget(t, out, out.BudgetUsed, 550)
		return out
	}
	if got := call("Who calls BillInvoice?", ""); len(got.Calls) != 2 {
		t.Fatalf("caller control: %+v", got)
	}
	for _, evidence := range []string{"", "passages_v1"} {
		if got := call("Who calls BillInvoice? Exclude tests.", evidence); len(got.Calls) != 1 || got.Calls[0].Caller != "Purchase" || len(got.Memories) != 0 {
			t.Errorf("caller scope: %+v", got)
		}
		if got := call("Where is BillInvoice defined? Exclude tests.", evidence); len(got.Symbols) != 1 || got.Symbols[0].Path != "billing.go" || len(got.Tests)+len(got.Memories) != 0 {
			t.Errorf("definition scope: %+v", got)
		}
		if got := call("Exclude tests. Review billing_test.go", evidence); len(got.Symbols)+len(got.Tests)+len(got.Memories) != 0 {
			t.Errorf("explicit exclusion bypassed by filename: %+v", got)
		}
	}
	got := call("Where is 'expired voucher' emitted? Exclude tests.", "passages_v1")
	if len(got.Matches) != 1 || got.Matches[0].Path != "billing.go" {
		t.Errorf("literal scope: %+v", got)
	}
}

func TestTaskPassageCanIncludeAdjacentFunctionContract(t *testing.T) {
	const code = "package serving\n\n// Stop prevents later handlers from running.\nfunc Stop() { cursor = limit }\n"
	a := passageApp(t, map[string]string{"routing.go": code})
	for _, mode := range []string{"auto_v1", "passages_v1"} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "What prevents later handlers from running?", Evidence: mode, TokenBudget: 200})
		if err != nil || len(got.Symbols) != 1 {
			t.Fatalf("%s: %+v %v", mode, got, err)
		}
		checkBudget(t, got, got.BudgetUsed, 200)
		s := got.Symbols[0]
		if s.StartLine != 3 || s.Line != 4 || s.Snippet != strings.TrimSuffix(strings.TrimPrefix(code, "package serving\n\n"), "\n") {
			t.Errorf("%s: missing contract or wrong location: %+v", mode, s)
		}
	}
}

func TestTaskPassageNamedTestRequest(t *testing.T) {
	a := taskApp(t)
	for _, mode := range []string{"auto_v1", "passages_v1"} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Which tests cover `Purchase`?", Evidence: mode})
		if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Symbol != "Purchase" || got.Symbols[0].Snippet != "" || len(got.Tests) != 1 || got.Tests[0].Symbol != "TestPurchase" {
			t.Errorf("%s lost requested test evidence: %+v %v", mode, got, err)
		}
	}
}
