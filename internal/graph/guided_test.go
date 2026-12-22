package graph

import (
	"slices"
	"testing"
)

func TestGuidedQuestionKeepsIndependentAnswer(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"billing.go": []byte("package shop\nfunc CalculateRefundAmount(){}\nfunc GetRefundAmount(){}\nfunc ProcessRefund(){}\n"),
		"queue.go":   []byte("package shop\nfunc ProcessQueue(){}\nfunc ProcessQueueEntry(){}\nfunc ProcessQueueRecord(){}\n"),
	})
	const question = "Which function calculates the refund amount?"
	original, err := e.Search(t.Context(), wt, question, "", "", 3)
	if err != nil || len(original) < 2 || original[0].Name != "CalculateRefundAmount" {
		t.Fatalf("independent result: %v, %v", qualNames(original), err)
	}
	for _, candidates := range [][]string{{"ProcessQueue"}, {original[1].Name}, {"ProcessQueue", "ProcessQueueEntry", "ProcessQueueRecord"}} {
		got, err := e.SearchGuided(t.Context(), wt, question, candidates, "", "", 3)
		if err != nil || len(got) < 2 || got[0].NodeID != original[0].NodeID || got[1].Name != candidates[0] || got[1].Match != "candidate" {
			t.Errorf("suggestions %v displaced the question: %v, %v", candidates, got, err)
		}
		if len(candidates) == 1 && candidates[0] == "ProcessQueue" && (len(got) != 3 || got[2].NodeID != original[1].NodeID) {
			t.Errorf("one suggestion displaced two results: %v", qualNames(got))
		}
	}
}

func TestGuidedNamesPreserveDefinitionIdentity(t *testing.T) {
	base := []SearchResult{
		{NodeID: "csv", Name: "Read", QualifiedName: "Reader.Read", Path: "data.go"},
		{NodeID: "docs", Name: "Read", QualifiedName: "Read", Path: "docs.go"},
	}
	exact := []SearchResult{
		{NodeID: "wrong", Name: "Read", QualifiedName: "Read", Path: "first.go"},
		base[0], base[1],
	}
	for name, want := range map[string]string{"read": "docs", "reader.read": "csv"} {
		r, ok := suggestion(name, base, exact)
		if !ok || r.NodeID != want {
			t.Errorf("suggestion %q: %+v", name, r)
		}
	}
	// A repeated hint should not consume an extra slot or hide the
	// same-named definition from the original question.
	got := guidedPage([]SearchResult{base[1], base[1]}, base, exact, []string{"Read"}, 3, conceptQuery{question: true})
	var ids []string
	for _, r := range got {
		ids = append(ids, r.NodeID)
	}
	if !slices.Equal(ids, []string{"csv", "docs", "wrong"}) {
		t.Fatalf("ranked IDs: %v", ids)
	}
}

func TestGuidedSearchCannotReplaceAnExactRelationship(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"billing.cs": []byte("public interface IInvoice {}\nclass Invoice : IInvoice {}\nclass Suggestion {}\n"),
	})
	for _, question := range []string{"Where is Invoice defined?", "Which classes implement IInvoice?", "Which classes implement MissingType?"} {
		got, err := e.SearchGuided(t.Context(), wt, question, []string{"Suggestion"}, "", "", 5)
		want, baseErr := e.Search(t.Context(), wt, question, "", "", 5)
		if err != nil || baseErr != nil || !slices.Equal(qualNames(got), qualNames(want)) {
			t.Errorf("%s: guided %v, base %v, errors %v %v", question, qualNames(got), qualNames(want), err, baseErr)
		}
	}
}
