package mcp

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestTaskOverview(t *testing.T) {
	// The top declaration fits the small budget in isolation. Sending it
	// first would crowd out other entry points and the link between them.
	app := taskCallsApp(t, `namespace Shop;
public record Refund(int Id) {
    // `+strings.Repeat("description ", 32)+`
    public bool IsValid() => Id > 0;
}
public static class RefundPolicy {
    public static bool Allow(Refund refund) => refund.IsValid();
    public static void Apply(Refund refund) {
        if (Allow(refund)) Save(refund);
    }
    static void Save(Refund refund) {}
}
public class Customer {
    public void Return(Refund r) { RefundPolicy.Apply(r); }
    public void Check(Refund r) { RefundPolicy.Allow(r); }
    [Fact] public void RejectsUnknown(){ RefundPolicy.Allow(new Refund(0)); }
    [Fact] public void AcceptsValid(){ RefundPolicy.Allow(new Refund(1)); }
}`)
	const prompt = "How do refunds work?"
	if _, err := recordBug(t.Context(), app, RecordBugInput{
		ErrorMessage: "Refund duplicated", Fix: "Check the receipt", Symbols: []string{"Shop.RefundPolicy.Allow"},
	}); err != nil {
		t.Fatal(err)
	}
	var out TaskContextOutput
	callTaskTool(t, connect(t, app), "get_task_context", map[string]any{"task": prompt, "include_snippet": true}, &out)
	checkBudget(t, out, out.BudgetUsed, 550)
	if len(out.Symbols) != taskSymbolLimit || out.Symbols[0].Symbol != "Shop.Refund" || !strings.Contains(out.Symbols[0].Snippet, "record Refund") {
		t.Fatalf("incomplete overview: %+v", out)
	}
	if !slices.ContainsFunc(out.Calls, func(c TaskCall) bool {
		return c.Caller == "Shop.RefundPolicy.Apply" && c.Callee == "Shop.RefundPolicy.Allow" &&
			c.Path == "worker.cs" && c.Line == 9 && c.Confidence == "high" && !c.IsTest
	}) {
		t.Errorf("missing direct link: %+v", out.Calls)
	}
	if len(out.Tests) != 1 || out.Tests[0].For != "Shop.RefundPolicy.Allow" || out.Tests[0].Confidence != "high" {
		t.Errorf("expected a direct test of the operation: %+v", out.Tests)
	}
	if len(out.Memories) != 1 || out.Memories[0].Fix != "Check the receipt" {
		t.Errorf("missing anchored fix: %+v", out.Memories)
	}
	// The agent can name the feature directly, including an exact
	// symbol that would ordinarily be handled as a definition.
	for _, topic := range []string{"refunds", "Refund", prompt} {
		var got TaskContextOutput
		callTaskTool(t, connect(t, app), "get_task_context", map[string]any{
			"task": topic, "overview": true, "include_snippet": true,
		}, &got)
		checkBudget(t, got, got.BudgetUsed, 550)
		if !slices.Equal(got.Symbols, out.Symbols) || !slices.Equal(got.Calls, out.Calls) || len(got.Memories) != 1 {
			t.Errorf("explicit topic %q lost evidence: %+v", topic, got)
		}
	}
	direct, err := GetTaskContext(t.Context(), app, TaskContextInput{Task: "Refund"})
	if err != nil || len(direct.Symbols) != 1 || direct.Symbols[0].Symbol != "Shop.Refund" {
		t.Errorf("plain identifier did not stay precise: %+v, %v", direct, err)
	}
	forms, err := os.ReadFile("testdata/agent_requests.txt")
	if err != nil {
		t.Fatal(err)
	}
	for _, form := range strings.Split(strings.TrimSpace(string(forms)), "\n") {
		task := strings.Replace(form, "{task}", prompt, 1)
		got, err := GetTaskContext(t.Context(), app, TaskContextInput{Task: task})
		if err != nil || len(got.Symbols) != taskSymbolLimit || !slices.Equal(got.Calls, out.Calls) {
			t.Errorf("instructions changed the overview for %q: %+v, %v", task, got, err)
		}
	}
	for _, budget := range []int{32, 70, 100, 150, 180, 240} {
		small, err := GetTaskContext(t.Context(), app, TaskContextInput{Task: prompt, TokenBudget: budget, IncludeSnippet: true})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, small, small.BudgetUsed, budget)
		if !small.Truncated || (budget >= 150 && len(small.Symbols) != taskSymbolLimit) {
			t.Errorf("budget %d: %+v", budget, small)
		}
		shown := func(symbol string) bool {
			return slices.ContainsFunc(small.Symbols, func(s TaskSymbol) bool { return s.Symbol == symbol })
		}
		for _, c := range small.Calls {
			if !shown(c.Caller) || !shown(c.Callee) {
				t.Errorf("unexplained link: %+v", small)
			}
		}
	}
}
