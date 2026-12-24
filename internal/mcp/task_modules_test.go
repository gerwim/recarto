package mcp

import (
	"strings"
	"testing"
)

func TestTaskFollowsModuleCalls(t *testing.T) {
	for _, tc := range []struct {
		ext, main, rule string
	}{
		{"go", "package billing\nfunc RenewalPrice(n int) int { return ComputeDiscount(n) }",
			"package billing\nfunc ComputeDiscount(n int) int { if n < 7 { return 0 }; return n / 7 }"},
		{"ts", "import { ComputeDiscount as price } from './rule.js'\nexport function RenewalPrice(n: number) { return price(n) }",
			"export function ComputeDiscount(n: number) { if (n < 7) return 0; return n / 7 }"},
		{"js", "const price = require('./rule')\nfunction RenewalPrice(n) { return price(n) }",
			"function ComputeDiscount(n) { if (n < 7) return 0; return n / 7 }\nmodule.exports = ComputeDiscount"},
		{"py", "from .rule import ComputeDiscount as price\ndef RenewalPrice(n): return price(n)\n",
			"def ComputeDiscount(n):\n    if n < 7: return 0\n    return n / 7\n"},
	} {
		t.Run(tc.ext, func(t *testing.T) {
			path := "billing/quote." + tc.ext
			target := "billing/rule." + tc.ext
			a := passageApp(t, map[string]string{path: tc.main, target: tc.rule})
			for _, q := range []string{"Who calls ComputeDiscount?", "What does RenewalPrice call?", "How does \x60RenewalPrice\x60 calculate the discount on a renewal?"} {
				got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: q, Evidence: "auto_v1", TokenBudget: 550})
				if err != nil {
					t.Fatal(err)
				}
				checkBudget(t, got, got.BudgetUsed, 550)
				if len(got.Calls) != 1 {
					t.Errorf("%s: expected one call, got %+v", q, got)
					continue
				}
				call := got.Calls[0]
				if call.Caller != "RenewalPrice" || call.Callee != "ComputeDiscount" || call.Line != 2 || call.Path != path || call.Confidence != "high" {
					t.Errorf("%s: wrong link %+v", q, call)
				}
				if strings.HasPrefix(q, "How") && (len(got.Symbols) != 2 || got.Symbols[1].Path != target || !strings.Contains(got.Symbols[1].Snippet+got.Symbols[1].Excerpt, "n < 7")) {
					t.Errorf("%s: missed delegated behavior %+v", q, got)
				}
			}
		})
	}
}
