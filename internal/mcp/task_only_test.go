package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/memory"
)

func TestTaskOnlyCatalogueAndHookVisibility(t *testing.T) {
	cfg := serveCfg(t, t.TempDir(), false)
	sv, err := app.Describe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	cs, closeTask := TaskOnly.startServe(t, cfg, func(ctx context.Context) (*app.App, error) {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return app.OpenContext(ctx, cfg)
		}
	})
	const task = "get_task_context"
	instructions := cs.InitializeResult().Instructions
	if !slices.Equal(toolNamed.FindAllString(instructions, -1), []string{task}) ||
		!strings.Contains(instructions, "auto_v1") {
		t.Errorf("initial instructions: %s", instructions)
	}
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil || len(listed.Tools) != 1 || listed.Tools[0].Name != task {
		t.Fatalf("task-only tools during open: %+v, %v", listed, err)
	}
	close(release)
	if app.ServerRunning(sv.RepoIDs[0]) || app.SharedStore(sv.RepoIDs[0]) {
		t.Error("task-only session enabled hook pointers to unavailable tools")
	}
	reply := callTool(t, cs, task, map[string]any{"task": "UnknownSymbol"})
	if reply.IsError {
		t.Errorf("get_task_context returned %s", resultText(reply))
	}
	_, closeAll := startServe(t, cfg, realOpen(cfg))
	if !app.ServerRunning(sv.RepoIDs[0]) || !app.SharedStore(sv.RepoIDs[0]) {
		t.Error("missing full or task-only session marker")
	}
	wantServeClosed(t, closeAll())
	if app.ServerRunning(sv.RepoIDs[0]) || app.SharedStore(sv.RepoIDs[0]) {
		t.Error("task-only session retained the full server's marker")
	}
	wantServeClosed(t, closeTask())
}

func TestTaskOnlyRequiresEnabledGraphTools(t *testing.T) {
	sv := app.Served{Features: features.Set{features.GraphTools: false}}
	if s := TaskOnly.serverInstructions(sv.Features); s != "" {
		t.Errorf("advice: %s", s)
	}
	err := TaskOnly.serve(t.Context(), sv, func(context.Context) (*app.App, error) {
		t.Error("opened a store even though the only tool is disabled")
		return nil, context.Canceled
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "graph-tools") {
		t.Errorf("disabled graph: %v", err)
	}
}

func TestTaskOnlyFollowupsStayWithinCatalogue(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"stock.py":         "class Warehouse:\n    # " + strings.Repeat("padding ", 400) + "\n    def unpack_order(self, box):\n        return box.open()\n",
		"ops.go":           "package ops\nfunc Serve() {}\nfunc Dispatch() {}\n",
		"other.py":         "def Serve():\n    pass\n",
		"web/package.json": "{\"dependencies\":{}}\n",
	})
	for _, tc := range []struct {
		task   string
		budget int
		notice string
	}{
		{"Who calls Serve?", 550, "Multiple definitions"},
		{"Who calls Dispatch?", 550, "No direct"},
		{"What version of paddle-old is pinned in web/package.json?", 550, "No verified setting"},
		{"Where is \"temporarily out of stock\" emitted?", 550, "No exact line"},
		{"How does `Warehouse` unpack an order?", 75, "Source exceeds budget"},
		{"How does `Warehouse` unpack an order?", 260, ""},
	} {
		got, err := TaskOnly.getTaskContext(t.Context(), a, TaskContextInput{Task: tc.task, Evidence: "auto_v1", TokenBudget: tc.budget})
		if err != nil {
			t.Errorf("%s: %v", tc.task, err)
			continue
		}
		checkBudget(t, got, got.BudgetUsed, tc.budget)
		hints := strings.Join(got.Notes, " ")
		if !strings.Contains(hints, tc.notice) || toolNamed.MatchString(hints) {
			t.Errorf("%s: %+v", tc.task, got)
		}
		if tc.notice == "" && (strings.Contains(hints, "exceeds budget") || len(got.Symbols) != 2) {
			t.Errorf("stale notice after adding a member: %+v", got)
		}
	}
}

func TestTaskOnlyDriftWarning(t *testing.T) {
	r := scopedResult{RecallResult: memory.RecallResult{
		Record:      &memory.Record{Kind: memory.KindDecision},
		DriftedRefs: []memory.Ref{{Type: memory.RefSymbol, Value: "PackOrders"}},
	}}
	full := taskMemory(r, taskRequest{tools: AllTools})
	single := taskMemory(r, taskRequest{tools: TaskOnly})
	if !strings.HasSuffix(full.Caveat, "PackOrders — verify and call rate_memory") ||
		single.Caveat != strings.TrimSuffix(full.Caveat, " and call rate_memory") {
		t.Fatalf("drift warning: full %q, task-only %q", full.Caveat, single.Caveat)
	}

	// A user-provided dispute takes priority over drift, even if its
	// wording happens to include the name of a tool.
	r.Record.ActiveDisputeCount = 1
	r.Record.DisputeReason = "Review and call rate_memory"
	got := taskMemory(r, taskRequest{tools: TaskOnly})
	if !strings.HasSuffix(got.Caveat, r.Record.DisputeReason) {
		t.Errorf("changed dispute: %q", got.Caveat)
	}
}

func TestCoreCatalogueToolsInstructionsAndFollowups(t *testing.T) {
	cfg := serveCfg(t, t.TempDir(), false)
	sv, err := app.Describe(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cs, closeCore := CoreTools.startServe(t, cfg, realOpen(cfg))
	defer func() { wantServeClosed(t, closeCore()) }()

	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	gotNames := make([]string, 0, len(listed.Tools))
	registered := make(map[string]bool, len(listed.Tools))
	for _, tl := range listed.Tools {
		gotNames = append(gotNames, tl.Name)
		registered[tl.Name] = true
	}
	slices.Sort(gotNames)
	wantNames := []string{
		"get_code_snippet", "get_memory", "get_task_context", "recall_memory",
		"record_bug", "record_memory", "search_content", "search_graph",
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Fatalf("core tools = %v, want %v", gotNames, wantNames)
	}
	if app.ServerRunning(sv.RepoIDs[0]) || !app.CoreServerRunning(sv.RepoIDs[0]) {
		t.Error("core server should mark CoreServerRunning without full ServerRunning")
	}

	for _, f := range []features.Set{
		nil,
		{features.MemoryTools: false},
		{features.GraphTools: false},
		{features.MemoryTools: false, features.GraphTools: false},
	} {
		instr := CoreTools.serverInstructions(f)
		if len(instr) > 300 {
			t.Errorf("core instructions (%d chars) exceed 300: %s", len(instr), instr)
		}
		for _, name := range toolNamed.FindAllString(instr, -1) {
			if !registered[name] || (!f.On(features.MemoryTools) && strings.Contains(name, "memory")) || (!f.On(features.GraphTools) && strings.Contains(name, "graph")) {
				t.Errorf("core instructions named unavailable tool %s for %v: %s", name, f, instr)
			}
		}
	}

	fullTools := listTools(t, newTestApp(t, "main"))
	fullSize := measure(t, fullTools)
	coreSet := make(map[string]bool, len(wantNames))
	for _, n := range wantNames {
		coreSet[n] = true
	}
	for k := range fullTools {
		if !coreSet[k] {
			delete(fullTools, k)
		}
	}
	coreSize := measure(t, fullTools)
	if coreSize.desc+coreSize.schema >= (fullSize.desc+fullSize.schema)/2 {
		t.Errorf("core definitions (%d) should be under half of full definitions (%d)",
			coreSize.desc+coreSize.schema, fullSize.desc+fullSize.schema)
	}

	// Drift warning and follow-up hints under CoreTools must only name core tools.
	r := scopedResult{RecallResult: memory.RecallResult{
		Record:      &memory.Record{Kind: memory.KindDecision},
		DriftedRefs: []memory.Ref{{Type: memory.RefSymbol, Value: "PackOrders"}},
	}}
	coreMem := taskMemory(r, taskRequest{tools: CoreTools})
	if strings.Contains(coreMem.Caveat, "rate_memory") || strings.Contains(r.viewFor(CoreTools).Caveat, "rate_memory") {
		t.Errorf("core drift caveat still names rate_memory: %q / %q", coreMem.Caveat, r.viewFor(CoreTools).Caveat)
	}
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"stock.py":         "class Warehouse:\n    # " + strings.Repeat("padding ", 400) + "\n    def unpack_order(self, box):\n        return box.open()\n",
		"ops.go":           "package ops\nfunc Serve() {}\nfunc Dispatch() {}\n",
		"other.py":         "def Serve():\n    pass\n",
		"web/package.json": "{\"dependencies\":{}}\n",
	})
	for _, task := range []string{
		"Who calls Serve?",
		"Who calls Dispatch?",
		"What version of paddle-old is pinned in web/package.json?",
		"How does `Warehouse` unpack an order?",
	} {
		got, err := CoreTools.getTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: "auto_v1", TokenBudget: 75})
		if err != nil {
			t.Fatalf("%s: %v", task, err)
		}
		for _, named := range toolNamed.FindAllString(strings.Join(got.Notes, " "), -1) {
			if !registered[named] {
				t.Errorf("%s named non-core tool %s in %v", task, named, got.Notes)
			}
		}
	}
}
