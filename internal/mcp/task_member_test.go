package mcp

import (
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/graph"
)

func TestTaskTypeMemberRetainsAnchorAndBudget(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const method = "def unpack_order(self, box):\n        return box.open()"
	code := "class Warehouse:\n    # " + strings.Repeat("padding ", 400) + "\n    " + method + "\n"
	a := passageApp(t, map[string]string{"stock.py": code})
	const task = "How does `Warehouse` unpack an order?"
	for _, mode := range []string{"auto_v1", "passages_v1"} {
		for _, budget := range []int{75, 260, 1500} {
			got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: mode, TokenBudget: budget})
			if err != nil || len(got.Symbols) == 0 || got.Symbols[0].Symbol != "Warehouse" || len(got.Calls) != 0 {
				t.Fatalf("%s/%d: %+v %v", mode, budget, got, err)
			}
			checkBudget(t, got, got.BudgetUsed, budget)
			switch budget {
			case 75:
				if len(got.Symbols) != 1 || got.Symbols[0].Ref == "" || !slices.Contains(got.Notes, sourceOversize) {
					t.Errorf("fallback: %+v", got)
				}
			case 260:
				if len(got.Symbols) != 2 || got.Symbols[0].Ref == "" || !got.Truncated || slices.Contains(got.Notes, sourceOversize) {
					t.Fatalf("missing evidence: %+v", got)
				}
				s := got.Symbols[1]
				if s.Relation != "member" || s.Symbol != "Warehouse.unpack_order" || s.Line != 3 || s.Path != "stock.py" || s.Snippet != method {
					t.Errorf("%s member: %+v", mode, s)
				}
			case 1500:
				if len(got.Symbols) != 1 || !strings.Contains(got.Symbols[0].Snippet, method) {
					t.Errorf("repeated enclosed member: %d symbols", len(got.Symbols))
				}
			}
		}
	}
}

func TestTaskTypeMemberKeepsAmbiguousDefinitions(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const task = "When does `Cabinet` close the drawer?"
	files := map[string]string{
		"office.go": "package office\ntype Cabinet struct{}\nfunc (*Cabinet) CloseDrawer() bool { return true }\n",
		"shop.py":   "class Cabinet:\n    def calculate_cost(self):\n        return 12\n",
	}
	for _, duplicate := range []bool{false, true} {
		if duplicate {
			files["shop.py"] = "class Cabinet:\n    def CloseDrawer(self):\n        return False\n"
		}
		a := passageApp(t, files)
		for _, mode := range []string{"auto_v1", "passages_v1"} {
			got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: mode, TokenBudget: 400})
			if err != nil || !got.Truncated || len(got.Symbols) < 2 || len(got.Notes) == 0 || len(got.Calls) != 0 {
				t.Fatalf("%s alternatives: %+v %v", mode, got, err)
			}
			for _, s := range got.Symbols[:2] {
				if s.Ref == "" || s.Symbol != "Cabinet" || s.Snippet != "" || s.Excerpt != "" {
					t.Errorf("lost definition: %+v", s)
				}
			}
			if duplicate {
				if len(got.Symbols) > 2 {
					t.Errorf("selected a shared name: %+v", got)
				}
			} else if len(got.Symbols) != 3 || got.Symbols[2].Relation != "member" || got.Symbols[2].Path != "office.go" || !strings.Contains(got.Symbols[2].Snippet, "return true") {
				t.Errorf("wrong additional evidence: %+v", got)
			}
		}
	}
}

func TestTaskTypeMemberScope(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{"cache.go": "package view\ntype LocalCache struct{}\nfunc (*LocalCache) FlushEntries() int { return 7 }\n"})
	const task = "How does `LocalCache` flush entries?"
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: "auto_v1"})
	if err != nil || len(got.Symbols) != 2 || got.Symbols[0].Snippet == "" || got.Symbols[1].Relation != "member" {
		t.Fatalf("detached receiver: %+v %v", got, err)
	}
	for _, in := range []TaskContextInput{
		{Task: task}, {Task: task, IncludeSnippet: true},
		{Task: "Where does `LocalCache` flush entries?", Evidence: "auto_v1"},
		{Task: "Show the definition of `LocalCache`", Evidence: "passages_v1"},
		{Task: "How does `LocalCache` flush entries in cache.go?", Evidence: "passages_v1"},
		{Task: "What is the history of `LocalCache` flushing entries?", Evidence: "auto_v1"},
		{Task: "Which tests cover `LocalCache` flushing entries?", Evidence: "passages_v1"},
		{Task: "When does `LocalCache` flush process logs?", Evidence: "passages_v1"},
	} {
		got, err := GetTaskContext(t.Context(), a, in)
		if err != nil || slices.ContainsFunc(got.Symbols, func(s TaskSymbol) bool { return s.Relation == "member" }) {
			t.Errorf("unexpected expansion: %+v %+v %v", in, got, err)
		}
	}
	rc := a.AllRepos()[0]
	hits, err := rc.Graph.SymbolsNamed(t.Context(), rc.Git.Worktree, []string{"LocalCache"}, 1)
	if err != nil || len(hits) != 1 {
		t.Fatal(err)
	}
	repo := repoState{rc: rc, fresh: graph.Freshness{State: graph.Refreshing}}
	anchor := taskMatch{repo: repo, hit: hits[0], source: namedTask}
	req := planTask(TaskContextInput{Task: task}, true)
	if req.memberOwners([]taskMatch{anchor}, got.Symbols[:1]) != nil {
		t.Error("allowed a stale scope")
	}
}

func TestTaskTypeMemberCannotRecruitMemory(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{"stock.go": "package stock\ntype Stockroom struct{}\nfunc (*Stockroom) CountBoxes() int { return 12 }\n"})
	for _, note := range []RecordMemoryInput{
		{Kind: "decision", Title: "Building layout", Body: "Separate incoming deliveries.", Files: []string{"stock.go"}, Symbols: []string{"Stockroom"}},
		{Kind: "decision", Title: "Shift change", Body: "Confirm the new operator.", Files: []string{"stock.go"}, Symbols: []string{"Stockroom.CountBoxes"}},
	} {
		if _, err := recordMemory(t.Context(), a, note); err != nil {
			t.Fatal(err)
		}
	}
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How does `Stockroom` count boxes?", Evidence: "auto_v1"})
	if err != nil || len(got.Symbols) != 2 || got.Symbols[1].Relation != "member" || len(got.Memories) != 1 || got.Memories[0].Title != "Building layout" {
		t.Errorf("role of an extra method: %+v %v", got, err)
	}
}

func TestTaskTypeMemberRustImpl(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{"src/lib.rs": `pub enum Color { Green, Blue }
impl Color {
    pub fn parse_channel(channel: u8) -> Color {
        if channel == 5 { Color::Green } else { Color::Blue }
    }
}`})
	for _, mode := range []string{"passages_v1", "auto_v1"} {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How does `Color` parse a channel number?", Evidence: mode, TokenBudget: 320})
		if err != nil || len(out.Symbols) != 2 || out.Symbols[0].Symbol != "Color" || len(out.Calls) > 0 {
			t.Fatalf("%s: %+v %v", mode, out, err)
		}
		m := out.Symbols[1]
		if m.Symbol != "Color.parse_channel" || m.Relation != "member" || !strings.Contains(m.Snippet, "channel == 5") {
			t.Errorf("%s: member %+v", mode, m)
		}
		checkBudget(t, out, out.BudgetUsed, 320)
	}
}
