package mcp

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestTaskCandidatesOnlyAppendLocations(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"shop.go":      "package shop\nfunc RefreshInventoryCache(){reload()}\nfunc ChargeCard() {charge()}\n",
		"shop_test.go": "package shop\nfunc TestChargeCard(){ChargeCard()}\n",
	})
	if _, err := recordMemory(t.Context(), a, RecordMemoryInput{Kind: "decision", Title: "Payment gateway", Body: "Pay in minor units.", Files: []string{"shop.go"}, Symbols: []string{"ChargeCard"}}); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"", "inline", "passages_v1", "auto_v1"} {
		in := TaskContextInput{Task: "How does the inventory cache refresh card balances?", Evidence: mode}
		if mode == "inline" {
			in.IncludeSnippet = true
			in.Evidence = ""
		}
		base, err := GetTaskContext(t.Context(), a, in)
		if err != nil || len(base.Symbols) == 0 || base.Symbols[0].Symbol != "RefreshInventoryCache" || len(base.Memories) != 0 {
			t.Fatalf("independent %q: %+v %v", mode, base, err)
		}
		in.CandidateSymbols = []string{"Missing", "TestChargeCard", "ChargeCard()", "ChargeCard"}
		got, err := GetTaskContext(t.Context(), a, in)
		if err != nil || len(got.Symbols) != len(base.Symbols)+1 {
			t.Fatalf("guided %q: %+v %v", mode, got, err)
		}
		checkBudget(t, got, got.BudgetUsed, 550)
		last := got.Symbols[len(base.Symbols)]
		if last.Match != "candidate" || last.Symbol != "ChargeCard" || last.Path != "shop.go" || last.Snippet != "" || last.Excerpt != "" {
			t.Fatalf("bad suggestion: %+v", last)
		}
		got.Symbols = got.Symbols[:len(base.Symbols)]
		got.BudgetUsed = base.BudgetUsed
		if !reflect.DeepEqual(got, base) {
			t.Errorf("suggestion changed independent evidence %q: %+v vs %+v", mode, base, got)
		}
	}
}

func TestTaskCandidatesOverMCP(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := taskApp(t)
	client := connect(t, a)
	const q = "How are calendar events synchronized at checkout?"
	var out TaskContextOutput
	callTaskTool(t, client, "get_task_context", map[string]any{"task": q, "candidate_symbols": []string{"CheckoutOrder"}, "include_snippet": true}, &out)
	if len(out.Symbols) != 1 || out.Symbols[0].Match != "candidate" || out.Symbols[0].Snippet != "" || len(out.Memories)+len(out.Tests)+len(out.Calls) != 0 {
		t.Fatalf("hint became independent evidence: %+v", out)
	}
	for _, task := range []string{
		"Where is Purchase defined?", "What calls CheckoutOrder?", "Who calls Missing?", "How does `Purchase` work?",
		"How does code in other.go send payments?", "Which tests cover account balances?", "What was the earlier decision about invoices?",
		"Which container image version is pinned?",
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, CandidateSymbols: []string{"CheckoutOrder", "Purchase"}})
		if err != nil || slices.ContainsFunc(got.Symbols, func(s TaskSymbol) bool { return s.Match == "candidate" }) {
			t.Errorf("%q leaked a suggestion: %+v %v", task, got, err)
		}
	}
}

func TestTaskCandidatesAmbiguityAndBudgets(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	_, _, _, a := servedGraphFixture(t, true)
	in := TaskContextInput{Task: "How does credit card verification acquire a lock?", CandidateSymbols: []string{"TryLockFile"}}
	got, err := GetTaskContext(t.Context(), a, in)
	if err != nil || len(got.Symbols) != 0 {
		t.Fatalf("ambiguous %v %v", got, err)
	}
	in.Repo = "second"
	got, err = GetTaskContext(t.Context(), a, in)
	if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Repo != "second" || got.Symbols[0].Match != "candidate" {
		t.Fatalf("scoped %v %v", got, err)
	}
	in.TokenBudget = got.BudgetUsed - 1
	got, err = GetTaskContext(t.Context(), a, in)
	if err != nil || len(got.Symbols) != 0 || !got.Truncated || got.BudgetUsed > in.TokenBudget {
		t.Fatalf("budget %v %v", got, err)
	}
	for _, invalid := range [][]string{{strings.Repeat("x", 257)}, make([]string, 9), {"https://user:veryprivatepass123@internal.corp"}} {
		in.CandidateSymbols = invalid
		if _, err := GetTaskContext(t.Context(), a, in); err == nil || strings.Contains(err.Error(), "veryprivate") {
			t.Errorf("unsafe validation: %v", err)
		}
	}
}

func TestTaskCandidatesPreferSupportOverGuessOrder(t *testing.T) {
	a := passageApp(t, map[string]string{
		"cache.ts": "export class Cache { clearCache() {} }\nexport function measureFuelConsumption() {}\n",
		"a.go":     "package store\nfunc ClearCache() {}\n",
		"b.go":     "package store\ntype Memory struct{}\nfunc (Memory) ClearCache() {}\n",
	})
	t.Setenv("RECARTO_SEMANTIC", "1")
	in := TaskContextInput{Task: "How is the cache cleared?", CandidateSymbols: []string{
		"measureFuelConsumption", "ClearCache", "Cache::clearCache",
	}}
	req := planTask(in, false)
	repos, err := req.contextRepos(t.Context(), a)
	if err != nil {
		t.Fatal(err)
	}
	got, err := req.suggestion(t.Context(), repos, nil)
	if err != nil || got == nil || got.Symbol != "Cache.clearCache" || got.Match != "candidate" {
		t.Fatalf("guided %v %v", got, err)
	}
	req.in.CandidateSymbols = req.in.CandidateSymbols[:2]
	if got, err := req.suggestion(t.Context(), repos, nil); err != nil || got != nil {
		t.Fatalf("ambiguous or unrelated hint: %v %v", got, err)
	}
}
