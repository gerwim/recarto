package mcp

import (
	"strings"
	"testing"
)

func TestTaskTypeAnswersCarryTheEvidence(t *testing.T) {
	a := taskCallsApp(t, `namespace Shop;
interface IJob {}
class Worker : IJob {}
class Priority : Worker {}
class Plugin : Vendor.IJob {}
`)
	for _, tc := range []struct{ query, name, relation, match string }{
		{"Which class implements Shop.IJob?", "Shop.Worker", "implements", ""},
		{"Which interfaces does Worker implement?", "Shop.IJob", "implements", ""},
		{"What extends Worker?", "Shop.Priority", "extends", ""},
		{"Show base types of Priority.", "Shop.Worker", "extends", ""},
		{"List subtypes of Vendor.IJob.", "Shop.Plugin", "extends", "name"},
	} {
		task, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.query, IncludeSnippet: true})
		if err != nil || len(task.Symbols) != 1 || task.Truncated || len(task.Tests)+len(task.Calls) != 0 {
			t.Fatalf("%s: %+v, %v", tc.query, task, err)
		}
		checkBudget(t, task, task.BudgetUsed, 550)
		row := task.Symbols[0]
		if row.Symbol != tc.name || row.Relation != tc.relation || row.Match != tc.match || row.Snippet == "" || row.Path != "worker.cs" {
			t.Errorf("%s: got %+v", tc.query, row)
		}
		search, err := searchGraph(t.Context(), a, SearchGraphInput{Query: tc.query, IncludeRefs: true})
		if err != nil || search.Count != 1 || search.Results[0].QualifiedName != tc.name ||
			search.Results[0].Match != tc.match || search.Results[0].Relation != tc.relation || search.Results[0].Ref == "" {
			t.Errorf("%s: search %+v, %v", tc.query, search, err)
		}
	}
	query := "Show the base types of Plugin."
	task, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: query, IncludeSnippet: true})
	if err != nil || len(task.Symbols) != 1 || task.Symbols[0].Symbol != "Vendor.IJob" || task.Symbols[0].Match != "name" ||
		task.Symbols[0].Path != "" || task.Symbols[0].Snippet != "" || !task.Truncated {
		t.Errorf("external base: %+v, %v", task, err)
	}
	search, err := searchGraph(t.Context(), a, SearchGraphInput{Query: query})
	if err != nil || search.Count != 0 || !strings.Contains(search.Hint, "find_implementations") {
		t.Errorf("no indexed target: %+v, %v", search, err)
	}
}

func TestTaskTypeBudgetAndMiss(t *testing.T) {
	a := taskCallsApp(t, `interface IJob {}
class A : IJob {} class B : IJob {} class C : IJob {}
class D : IJob {} class E : IJob {} class F : IJob {}`)
	for _, n := range []int{32, 90, 160, 550} {
		task, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Which types implement IJob?", TokenBudget: n})
		if err != nil || !task.Truncated || n == 550 && len(task.Symbols) != taskSymbolLimit {
			t.Fatalf("budget %d: %+v, %v", n, task, err)
		}
		checkBudget(t, task, task.BudgetUsed, n)
	}
	task, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Which types implement NewJob?"})
	if err != nil || len(task.Symbols) > 0 || len(task.Notes) == 0 {
		t.Errorf("unrelated names: %+v, %v", task, err)
	}
}

func TestTaskTypeAnswersForGo(t *testing.T) {
	a := taskSourceApp(t, "files.go", `package files
type Dumper interface { Dump([]byte) error }
type Disk struct{}
func (*Disk) Dump([]byte) error {return nil}
type Skip struct{}
func (Skip) Dump(string) error {return nil}
`)
	ctx := t.Context()
	const q = "Which structs implement files.Dumper?"
	task, err := GetTaskContext(ctx, a, TaskContextInput{Task: q, IncludeSnippet: true})
	if err != nil || len(task.Symbols) != 1 || task.Truncated {
		t.Fatalf("task %+v: %v", task, err)
	}
	checkBudget(t, task, task.BudgetUsed, 550)
	s := task.Symbols[0]
	if s.Symbol != "Disk" || s.Path != "files.go" || s.Line != 3 || s.Relation != "implements" || s.Match != "pointer_methods" || !strings.Contains(s.Snippet, "type Disk struct") {
		t.Errorf("symbol %+v", s)
	}
	search, err := searchGraph(ctx, a, SearchGraphInput{Query: q, IncludeRefs: true})
	if err != nil || len(search.Results) != 1 || search.Results[0].Ref == "" || search.Results[0].Match != s.Match {
		t.Fatalf("search %+v: %v", search, err)
	}
	impl, err := findImplementations(ctx, a, FindImplementationsInput{Symbol: search.Results[0].Ref, Direction: "up"})
	if err != nil || len(impl.Results) != 1 || impl.Results[0].Line != 2 || impl.Results[0].Kind != "interface" || impl.Results[0].Match != "pointer_methods" {
		t.Errorf("interfaces %+v: %v", impl, err)
	}
}
