package mcp

import (
	"reflect"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/retrieval"
)

func TestTaskPassageIncludesInput(t *testing.T) {
	const init = "quota := capacity()"
	const guard = "if quota <= 0 { return denied }"
	const pair = init + "\n\t" + guard
	src := "package limits\nfunc CheckQuota() int {\n\t// " + strings.Repeat("padding ", 300) + "\n\t" + pair + "\n\treturn allowed\n}"
	a := passageApp(t, map[string]string{"limits.go": src})
	for _, mode := range []string{"auto_v1", "passages_v1"} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "When does CheckQuota return denied if quota runs out?", Evidence: mode, TokenBudget: 200})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, got, got.BudgetUsed, 200)
		if len(got.Symbols) == 0 {
			t.Fatal("missing symbol")
		}
		s := got.Symbols[0]
		if s.Ref == "" || s.StartLine != 4 || s.EndLine < 5 || !strings.Contains(s.Excerpt, pair) || !strings.Contains(src, s.Excerpt) {
			t.Errorf("%s: expected setup and guard from the same definition, got %+v", mode, s)
		}
	}
}

func TestIncludeInputReservesExistingEvidence(t *testing.T) {
	base := func() TaskContextOutput {
		out := TaskContextOutput{
			Truncated: true,
			Symbols: []TaskSymbol{
				{Symbol: "Charge", Ref: "ref:verified", Signature: "func Charge(userID int) error", Excerpt: "if limit == 0 { return denied }", StartLine: 3, EndLine: 3},
				{Symbol: "Refund", Line: 52, Path: "account.go"},
			},
			Calls:    []TaskCall{{Caller: "Charge", Callee: "Refund", Line: 3}},
			Memories: []TaskMemory{{ID: "note", Title: "Use the account quota"}},
		}
		measureBudget(&out, &out.BudgetUsed)
		return out
	}
	p := retrieval.Passage{Text: "limit := currentLimit()\n" + base().Symbols[0].Excerpt, StartLine: 2, EndLine: 3, Excerpt: true}
	for _, ranked := range []bool{false, true} {
		want, got := base(), base()
		budget := got.BudgetUsed
		large := p
		large.Text = strings.Repeat("long", 100) + p.Text
		got.includeInput(0, large, budget, ranked)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("oversized extension changed the page: %+v", got)
		}
		got.includeInput(0, p, budget, ranked)
		if ranked {
			want.Symbols[0].Excerpt = p.Text
			want.Symbols[0].Signature = ""
			want.Symbols[0].StartLine = 2
			measureBudget(&want, &want.BudgetUsed)
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("ranked %v: got %+v, want %+v", ranked, got, want)
		}
		checkBudget(t, got, got.BudgetUsed, budget)
	}
}
