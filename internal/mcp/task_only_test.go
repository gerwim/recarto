package mcp

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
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
	if app.ServerRunning(sv.RepoIDs[0]) {
		t.Error("task-only session enabled hook pointers to unavailable tools")
	}
	reply := callTool(t, cs, task, map[string]any{"task": "UnknownSymbol"})
	if reply.IsError {
		t.Errorf("get_task_context returned %s", resultText(reply))
	}
	_, closeAll := startServe(t, cfg, realOpen(cfg))
	if !app.ServerRunning(sv.RepoIDs[0]) {
		t.Error("missing full session marker")
	}
	wantServeClosed(t, closeAll())
	if app.ServerRunning(sv.RepoIDs[0]) {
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
