package mcp

import (
	"strings"
	"testing"
)

func TestTaskPassageLiteralMCP(t *testing.T) {
	const phrase = "CacheClient failed: not in core.go"
	const source = "package cache\nfunc Load() {\n\tpanic(\"" + phrase + "\")\n}\n"
	a := passageApp(t, map[string]string{"load.go": source, "other.go": source, "core.go": "package cache\nfunc CacheClient() {}\n"})
	cs := connect(t, a)
	ask := func(suffix string, budget int) TaskContextOutput {
		t.Helper()
		var out TaskContextOutput
		callTaskTool(t, cs, "get_task_context", map[string]any{
			"task": "Where is the error \"" + phrase + "\"" + suffix + "?", "evidence": "passages_v1", "token_budget": budget,
		}, &out)
		checkBudget(t, out, out.BudgetUsed, budget)
		return out
	}
	out := ask("", 550)
	if out.Truncated || len(out.Matches) != 2 || len(out.Symbols) != 0 {
		t.Fatalf("quoted path or name restricted search: %+v", out)
	}
	out = ask(" in other.go", 550)
	if out.Truncated || len(out.Matches) != 1 || out.Matches[0].Symbol != "Load" || out.Matches[0].Line != 3 ||
		out.Matches[0].Path != "other.go" || !strings.Contains(out.Matches[0].Text, phrase) {
		t.Fatalf("explicit scope lost: %+v", out)
	}
	out = ask(" in missing.go", 550)
	if len(out.Matches)+len(out.Symbols) != 0 || !strings.Contains(strings.Join(out.Notes, " "), "search_content") {
		t.Fatalf("missing file: %+v", out)
	}
	if out = ask("", 32); !out.Truncated || len(out.Matches) != 0 {
		t.Fatalf("tiny budget split a line: %+v", out)
	}
}

func TestTaskLiteralOnAllPresentationModes(t *testing.T) {
	const source = "package p\nfunc Open() { panic(\"missing required file\") }\n"
	a := passageApp(t, map[string]string{"open.go": source})
	for _, in := range []TaskContextInput{{}, {IncludeSnippet: true}, {Evidence: "passages_v1"}, {Evidence: "auto_v1"}} {
		in.Task = `Where is "missing required file" emitted?`
		out, err := GetTaskContext(t.Context(), a, in)
		if err != nil || len(out.Matches) != 1 || out.Matches[0].Symbol != "Open" || out.Matches[0].Line != 2 || out.Truncated {
			t.Errorf("%+v: %+v %v", in, out, err)
		}
	}
}

func TestTaskLiteralRequiresClearIntentAndSingleRepo(t *testing.T) {
	const q = "Where is 'hello world' emitted?"
	for _, req := range []TaskContextInput{
		{Task: q, Overview: true, Evidence: "passages_v1"},
		{Task: "Where does WriteOrder fail with 'hello world'?", Evidence: "passages_v1"},
	} {
		if planTask(req, req.Evidence != "").literal != "" {
			t.Errorf("unexpected literal route for %+v", req)
		}
	}
	_, _, _, a := servedGraphFixture(t, true)
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: q, Evidence: "passages_v1"})
	if err != nil || !out.Truncated || len(out.Matches) != 0 || !strings.Contains(strings.Join(out.Notes, " "), "Select a repo") {
		t.Fatalf("unscoped request: %+v %v", out, err)
	}
}
