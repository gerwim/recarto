package mcp

import (
	"slices"
	"strings"
	"testing"
)

func TestTaskPassageJoinsOnlyScopedReferences(t *testing.T) {
	a := passageApp(t, map[string]string{"queue.go": "package jobs\n// Schedules unclaimed assignments after a timeout.\nfunc RetryAssignments() { resubmit() }\nfunc AdjustLabels() {}\n"})
	for _, m := range []RecordMemoryInput{
		{Kind: "decision", Title: "Packing slips", Body: "Choose violet paper for the depot.", Files: []string{"queue.go"}, Symbols: []string{"AdjustLabels"}},
		{Kind: "decision", Title: "Load limits", Body: "Use a quota of four workers.", Files: []string{"queue.go"}, Symbols: []string{"RetryAssignments"}},
		{Kind: "decision", Title: "Rollout", Body: "Get approval from the operations team.", Files: []string{"queue.go"}},
	} {
		if _, err := recordMemory(t.Context(), a, m); err != nil {
			t.Fatal(err)
		}
	}
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How are unclaimed assignments scheduled after a timeout?", Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Symbol != "RetryAssignments" || len(got.Memories) != 2 {
		t.Fatalf("want relevant code, a paired note and a file-wide note: %+v %v", got, err)
	}
	for _, note := range got.Memories {
		if note.Title == "Packing slips" {
			t.Errorf("irrelevant symbol in same file: %+v", note)
		}
	}
}

func TestTaskPassageKeepsExplicitSubjectsBeforeLimit(t *testing.T) {
	files := make(map[string]string)
	names := []string{"TicketAlpha", "TicketBravo", "TicketCharlie", "TicketDelta", "TicketEcho", "TicketFoxtrot"}
	for i, name := range names {
		files[string(rune('a'+i))+".go"] = "package tracker\nfunc " + name + "() {}\n"
	}
	a := passageApp(t, files)
	note, err := recordMemory(t.Context(), a, RecordMemoryInput{
		Kind: "decision", Title: "Dispatch", Body: "Route all requests through the night desk.", Files: []string{"f.go"}, Symbols: []string{"TicketFoxtrot"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{
			Task: "Review " + strings.Join(names, ", ") + ". Which has a previous decision?", TokenBudget: 4000, Evidence: "passages_v1",
		})
		if err != nil || len(got.Memories) != 1 || got.Memories[0].ID != note.ID || got.Memories[0].For != "TicketFoxtrot" {
			t.Fatalf("lost explicit subject: %+v %v", got, err)
		}
		slices.Reverse(names)
	}
}

func TestTaskPassageHistoryPriorityAndBugFields(t *testing.T) {
	const cause = "A stale attempt counter crossed a transaction boundary."
	const fix = "Commit the retry and counter in one transaction."
	a := passageApp(t, map[string]string{"queue.go": "package jobs\nfunc PrepareJob() { /*" + strings.Repeat("x", 1300) + "*/ }\n"})
	if _, err := recordBug(t.Context(), a, RecordBugInput{ErrorMessage: "Unexpected retry", RootCause: cause, Fix: fix, File: "queue.go", Symbols: []string{"PrepareJob"}}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		task, cause, fix string
	}{
		{"What was the recorded root cause for PrepareJob?", cause, ""},
		{"What was the recorded fix for PrepareJob?", "", fix},
		{"What was the cause and fix recorded for PrepareJob?", cause, fix},
		{"Why did PrepareJob fail?", cause, ""},
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.task, TokenBudget: 405, Evidence: "passages_v1"})
		if err != nil || len(got.Memories) != 1 || got.Memories[0].RootCause != tc.cause || got.Memories[0].Fix != tc.fix || got.Memories[0].Excerpt != "" {
			t.Errorf("%s: wrong bug fields: %+v %v", tc.task, got.Memories, err)
		}
		if len(got.Symbols) != 1 || got.Symbols[0].Ref == "" || !got.Truncated {
			t.Errorf("missing continuation: %+v", got.Symbols)
		}
		checkBudget(t, got, got.BudgetUsed, 405)
	}
	for field, want := range map[string]int64{"cause": 2, "cause_and_fix": 1, "fix": 1, "title": 0} {
		n, err := a.Ledger.Get(t.Context(), "lifetime", "recall_task_"+field)
		if err != nil || n != want {
			t.Errorf("%d displays of %s, want %d: %v", n, field, want, err)
		}
	}
	var age, count int
	if err := a.Store.DB.QueryRow(`SELECT last_used_epoch, recall_count FROM memories`).Scan(&age, &count); err != nil || age != 0 || count != 4 {
		t.Errorf("task displays changed use, epoch=%d count=%d: %v", age, count, err)
	}
}

func TestTaskPassageOverloadsCannotHideAnotherSubject(t *testing.T) {
	const code = "class Ledger {\n" +
		"void Bill(int x) {} void Bill(uint x) {} void Bill(bool x) {} void Bill(string x) {}\n" +
		"void Bill(float x) {} void Bill(double x) {} void Bill(decimal x) {} void Bill(byte x) {}\n" +
		"void Archive() {}\n}"
	a := passageApp(t, map[string]string{"Ledger.cs": code})
	recorded, err := recordMemory(t.Context(), a, RecordMemoryInput{Kind: "decision", Title: "Evidence", Body: "Retain evidence for each quarter.", Files: []string{"Ledger.cs"}, Symbols: []string{"Ledger.Archive"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Review Ledger.Bill and Ledger.Archive. Which has a decision?", Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) < 3 || !got.Truncated || len(got.Memories) != 1 || got.Memories[0].ID != recorded.ID || got.Memories[0].For != "Ledger.Archive" {
		t.Fatalf("missing second subject or ambiguity: %+v %v", got, err)
	}
	for _, s := range got.Symbols {
		if s.Symbol == "Ledger.Bill" && (s.Ref == "" || s.Snippet != "" || s.Excerpt != "") {
			t.Errorf("guessed an overload: %+v", s)
		}
	}
}

func TestTaskNeverWidensMissingFileScope(t *testing.T) {
	a := taskApp(t)
	_, err := recordMemory(t.Context(), a, RecordMemoryInput{Kind: "decision", Body: "The cash desk is closed.", Files: []string{"checkout.go"}, Symbols: []string{"CheckoutOrder"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range []TaskContextInput{{}, {IncludeSnippet: true}, {Evidence: "passages_v1"}} {
		for _, task := range []string{"How does CheckoutOrder work in missing.go?", "Where does missing.go handle checkout orders?"} {
			in.Task = task
			got, err := GetTaskContext(t.Context(), a, in)
			if err != nil || len(got.Symbols) > 0 || len(got.Memories) > 0 || len(got.Notes) == 0 {
				t.Errorf("widened a missing path for %+v: %+v %v", in, got, err)
			}
		}
	}
}

func TestTaskPassageFileRequestKeepsFileMemoryWithoutGuessingASymbol(t *testing.T) {
	a := taskApp(t)
	note, err := recordMemory(t.Context(), a, RecordMemoryInput{
		Kind: "decision", Title: "Routing", Body: "Keep both exports stable for the legacy billing client.", Files: []string{"checkout.go"},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "checkout.go", Evidence: "passages_v1"})
	if err != nil || len(out.Memories) != 1 || out.Memories[0].ID != note.ID {
		t.Fatalf("expected file history alone, got %+v: %v", out, err)
	}
}

func TestTaskPassageAnchorRequiresSameRepository(t *testing.T) {
	a, _, _ := servedApp(t, "team")
	a.Codeless = true // Enter through the shared, non-code working directory.
	for _, repo := range []string{"repo1", "repo2"} {
		if _, err := recordMemory(t.Context(), a, RecordMemoryInput{
			Repo: repo, Kind: "decision", Title: "AlphaLookup protocol", Body: "AlphaLookup must record dropped packets.", Symbols: []string{"AlphaLookup"},
		}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "AlphaLookup", Evidence: "passages_v1"})
	if err != nil || len(got.Symbols) != 1 || got.Symbols[0].Repo != "repo1" || len(got.Memories) != 1 || got.Memories[0].Repo != "repo1" {
		t.Errorf("a name in one repo activated a different repo's history: %+v, %v", got, err)
	}
}

func TestTaskHistoryIgnoresIncidentalAlternatives(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"queue.go": "package jobs\nfunc RetryAssignments() { resubmit() }\nfunc RetryReports() { archive() }\n",
	})
	for _, r := range []RecordMemoryInput{
		{Kind: "decision", Title: "Load limits", Body: "Use a quota of four workers.", Files: []string{"queue.go"}, Symbols: []string{"RetryAssignments"}},
		{Kind: "decision", Title: "Packing slips", Body: "Choose violet paper for the depot.", Files: []string{"queue.go"}, Symbols: []string{"RetryReports"}},
		{Kind: "decision", Title: "Labels", Body: "Use plain paper.", Symbols: []string{"RetryReports"}},
	} {
		if _, err := recordMemory(t.Context(), a, r); err != nil {
			t.Fatal(err)
		}
	}
	for _, snippet := range []bool{false, true} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "retry assignments", IncludeSnippet: snippet})
		if err != nil || len(got.Symbols) < 2 || got.Symbols[0].Symbol != "RetryAssignments" || got.Symbols[1].Symbol != "RetryReports" {
			t.Fatalf("expected ranked alternatives: %+v %v", got, err)
		}
		if len(got.Memories) != 1 || got.Memories[0].Title != "Load limits" {
			t.Errorf("incidental history: %+v", got.Memories)
		}
	}
}
