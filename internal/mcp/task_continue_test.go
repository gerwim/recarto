package mcp

import (
	"strings"
	"testing"
)

func TestTaskAutoFollowsARelevantCallThroughAWrapper(t *testing.T) {
	const question = "How does \x60PriceQuote\x60 calculate the discount on a renewal?"
	// The first and last calls to rate have the same target as the one that
	// matters. Charge the relevant call site, even when the middle is trimmed.
	source := `package billing
func PriceQuote(n int) int { return calculate(n) }
func calculate(n int) int {
    base := rate(n)
    // ` + strings.Repeat("padding ", 122) + `
    discount := rate(n/2)
    if discount < 0 { return 0 }
    tax := rate(base)
    return base + tax - discount
}
func rate(n int) int {
    if n < 7 { return 0 }
    return n / 7
}
`
	a := passageApp(t, map[string]string{"billing.go": source})
	ask := func(q, mode string, budget int) TaskContextOutput {
		t.Helper()
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: q, Evidence: mode, TokenBudget: budget})
		if err != nil {
			t.Fatalf("%d: %v", budget, err)
		}
		checkBudget(t, got, got.BudgetUsed, budget)
		return got
	}
	var excerpt, full bool
	for _, b := range []int{32, 76, 108, 160, 197, 228, 270, 312, 376, 410, 470, 510, 550, 750} {
		got := ask(question, "auto_v1", b)
		if len(got.Symbols) < 3 {
			if len(got.Calls) > 1 {
				t.Errorf("%d: dangling call %+v", b, got)
			}
			continue
		}
		if len(got.Symbols) != 3 || len(got.Calls) != 2 || got.Calls[0].Line != 2 || got.Calls[1].Line != 6 || got.Calls[1].Callee != "rate" || got.Calls[1].Caller != "calculate" || !strings.Contains(got.Symbols[2].Snippet+got.Symbols[2].Excerpt, "n < 7") {
			t.Fatalf("%d: missing evidence %+v", b, got)
		}
		middle := got.Symbols[1]
		if middle.Excerpt != "" {
			excerpt = true
			if !got.Truncated || middle.Ref == "" || middle.StartLine != 6 || middle.EndLine != 7 || !strings.Contains(source, middle.Excerpt) {
				t.Errorf("unusable excerpt: %+v", middle)
			}
		} else {
			full = true
		}
	}
	if !full || !excerpt {
		t.Errorf("full=%t excerpt=%t", full, excerpt)
	}
	for _, row := range []struct{ q, mode string }{
		{question, "passages_v1"}, {question + " In billing.go.", "auto_v1"}, {"What does \x60PriceQuote\x60 return for a renewal?", "auto_v1"},
	} {
		got := ask(row.q, row.mode, 750)
		if len(got.Symbols) > 2 || len(got.Calls) > 1 {
			t.Errorf("unrequested continuation %+v: %+v", row, got)
		}
	}
}
