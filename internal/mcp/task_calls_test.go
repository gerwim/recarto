package mcp

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

func TestTaskCallsUseTheCallerLocationInBothDirections(t *testing.T) {
	a := taskApp(t)
	for _, tc := range []struct{ task, root string }{
		{"Who calls CheckoutOrder?", "CheckoutOrder"},
		{"What does Purchase call?", "Purchase"},
		{"Where is CheckoutOrder called in checkout.go?", "CheckoutOrder"},
	} {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.task})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, 550)
		if len(out.Symbols) != 1 || out.Symbols[0].Symbol != tc.root || len(out.Calls) != 1 || len(out.Tests) != 0 {
			t.Fatalf("%s returned %+v", tc.task, out)
		}
		c := out.Calls[0]
		if c.Caller != "Purchase" || c.Callee != "CheckoutOrder" || c.Path != "checkout.go" || c.Line != 3 || c.IsTest || c.Confidence == "low" {
			t.Errorf("%s returned %+v", tc.task, c)
		}
	}
	for _, n := range []int{32, 51, 78, 100, 150, 240, 550} {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Who calls CheckoutOrder?", TokenBudget: n, IncludeSnippet: true})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, n)
		if len(out.Calls) == 0 && !out.Truncated {
			t.Fatalf("missing budget flag at %d: %+v", n, out)
		}
	}
}

func taskCallsApp(t *testing.T, code string) *app.App {
	t.Helper()
	return taskSourceApp(t, "worker.cs", code)
}

func taskSourceApp(t *testing.T, name, code string) *app.App {
	t.Helper()
	a := newTestApp(t, "main")
	wt := t.TempDir()
	a.Git.Worktree = wt
	if err := os.WriteFile(filepath.Join(wt, name), []byte(code), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := a.Graph.Reconcile(t.Context(), wt, graph.FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	return a
}

func TestTaskCallsRespectTestsAndFanout(t *testing.T) {
	var src strings.Builder
	src.WriteString("namespace App; class Worker { void ExecuteJob() {}\n")
	for i := range 36 {
		fmt.Fprintf(&src, "void Run%d(){ ExecuteJob(); }\n", i)
	}
	src.WriteString("[Fact] void Check(){ ExecuteJob(); }\n}\n")
	a := taskCallsApp(t, src.String())
	tests, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Which tests call ExecuteJob?"})
	if err != nil || len(tests.Calls) != 1 || !tests.Calls[0].IsTest || tests.Calls[0].Caller != "App.Worker.Check" || tests.Truncated {
		t.Fatalf("test filter applied after caller cutoff: %+v, %v", tests, err)
	}
	all, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Which methods call ExecuteJob?"})
	if err != nil || len(all.Calls) != taskCallLimit || all.Calls[0].IsTest || !all.Truncated {
		t.Fatalf("fanout: %+v, %v", all, err)
	}
}

func TestTaskCallsDoNotFollowGuesses(t *testing.T) {
	a := taskCallsApp(t, `namespace Shop;
class Api { public void Save() {} }
class Other { public void Save() {} }
class Worker {
    void Begin(dynamic unknown){ unknown.Save(); }
}`)
	for _, tc := range []struct{ task, note string }{
		{"Who calls Api.Save?", "No direct callers"},
		{"What does Begin call?", "No direct callees"},
		{"Who calls Save?", "trace_call_path"},
		{"Who calls NonexistentSave?", "No exact indexed definition"},
	} {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.task, IncludeSnippet: true})
		if err != nil || len(out.Calls) != 0 || !strings.Contains(strings.Join(out.Notes, " "), tc.note) {
			t.Errorf("%s: %+v, %v", tc.task, out, err)
		}
		if tc.task == "Who calls NonexistentSave?" && len(out.Symbols) != 0 {
			t.Errorf("wrong definition returned: %+v", out.Symbols)
		}
		if tc.task == "Who calls Save?" && (len(out.Symbols) != 2 || out.Symbols[0].Ref == "" || out.Symbols[0].Snippet != "") {
			t.Errorf("no overload selection: %+v", out.Symbols)
		}
	}
}
