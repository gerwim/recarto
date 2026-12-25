package mcp

import (
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/graph"
)

const priceAlternatives = "class Cart {\n" +
	" int Price(int n) { if (n < 0) throw new RangeError(); return n; }\n" +
	" int Price(string n) { return Price(Parse(n)); }\n" +
	"}"
const priceQuestion = "When does `Cart.Price` throw a range error?"

func TestTaskAllAlternativeSourcesOrNone(t *testing.T) {
	a := passageApp(t, map[string]string{"Cart.cs": priceAlternatives})
	for _, mode := range []string{"auto_v1", "passages_v1"} {
		for _, budget := range []int{110, 180, 240, 550} {
			out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: priceQuestion, Evidence: mode, TokenBudget: budget})
			if err != nil {
				t.Fatal(err)
			}
			checkBudget(t, out, out.BudgetUsed, budget)
			bodies := 0
			for _, s := range out.Symbols {
				if s.Snippet != "" || s.Excerpt != "" {
					bodies++
				}
			}
			if bodies == 0 && budget != 550 {
				continue
			}
			if len(out.Symbols) != 2 || bodies != 2 || len(out.Calls) != 0 || len(out.Notes) == 0 || !out.Truncated {
				t.Fatalf("%s %d: lost alternative or inferred a call: %+v", mode, budget, out)
			}
			s1, s2 := out.Symbols[0], out.Symbols[1]
			if s1.Ref == "" || s2.Ref == "" || s1.Ref == s2.Ref {
				t.Errorf("lost identity: %+v", out.Symbols)
			}
			if budget == 550 && (!strings.Contains(s1.Snippet+s2.Snippet, "RangeError") || !strings.Contains(s1.Snippet+s2.Snippet, "Parse(n)")) {
				t.Fatalf("missing alternative evidence: %+v", out.Symbols)
			}
		}
	}
}

func TestTaskAlternativeSourcesRequireACompleteFreshPage(t *testing.T) {
	a := passageApp(t, map[string]string{"Cart.cs": priceAlternatives})
	for _, in := range []TaskContextInput{
		{Task: priceQuestion}, {Task: priceQuestion, IncludeSnippet: true},
		{Task: "Where does `Cart.Price` throw a range error?", Evidence: "auto_v1"},
		{Task: "Why does `Cart.Price` throw a range error in Cart.cs?", Evidence: "passages_v1"},
		{Task: "Which tests cover `Cart.Price` throwing a range error?", Evidence: "auto_v1"},
		{Task: "What is the history of `Cart.Price` throwing a range error?", Evidence: "auto_v1"},
		{Task: "How does `Cart.Price` enforce the currency policy?", Evidence: "auto_v1"},
	} {
		got, err := GetTaskContext(t.Context(), a, in)
		if err != nil || slices.ContainsFunc(got.Symbols, func(s TaskSymbol) bool { return s.Snippet != "" || s.Excerpt != "" }) {
			t.Errorf("%s unexpectedly returned source: %+v %v", in.Task, got, err)
		}
	}
	req := planTask(TaskContextInput{Task: priceQuestion, Evidence: "passages_v1"}, true)
	rc := a.AllRepos()[0]
	repo := repoState{rc: rc, fresh: graph.Freshness{State: graph.Fresh}}
	hits, err := taskMatches(t.Context(), []repoState{repo}, req.in, req.clues)
	if err != nil || len(hits) != 2 {
		t.Fatalf("page %v %v", hits, err)
	}
	shown, _ := taskLocations(t.Context(), a, hits)
	if !req.completeNamedPage(hits, shown) || req.completeNamedPage(hits, shown[:1]) {
		t.Fatal("incomplete page test")
	}
	ref := shown[1].Ref
	shown[1].Ref = "changed"
	if req.completeNamedPage(hits, shown) {
		t.Error("accepted a different ref")
	}
	shown[1].Ref = ref
	hits[0].repo.fresh.State = graph.Refreshing
	if req.completeNamedPage(hits, shown) {
		t.Error("accepted a stale scope")
	}
}

func TestTaskMissingAlternativeSourcePreservesOnlyLocations(t *testing.T) {
	for _, source := range []string{
		strings.ReplaceAll(priceAlternatives, "\n", " "),
		strings.Replace(priceAlternatives, "Parse(n)", `Parse("ghp_`+strings.Repeat("x", 36)+`")`, 1),
	} {
		a := passageApp(t, map[string]string{"Cart.cs": source})
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: priceQuestion, Evidence: "auto_v1"})
		if err != nil || len(out.Symbols) != 2 || slices.ContainsFunc(out.Symbols, func(s TaskSymbol) bool {
			return s.Ref == "" || s.Snippet != "" || s.Excerpt != ""
		}) {
			t.Errorf("expected both refs only: %+v %v", out, err)
		}
	}
}
