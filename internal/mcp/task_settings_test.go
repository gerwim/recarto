package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTaskReadsTheRequestedDeclaration(t *testing.T) {
	a := passageApp(t, map[string]string{
		"Dockerfile.api":   "ARG DOCK_VERSION=2.5.0\nFROM service/dock:$DOCK_VERSION\n",
		"Dockerfile.audit": "ARG DOCK_VERSION=1.1.0\n",
		"dock.ts":          "export function updateDockVersion() { return send() }\n",
	})
	cs := connect(t, a)
	ask := func(task string, mode string, budget int) TaskContextOutput {
		t.Helper()
		args := map[string]any{"task": task, "token_budget": budget}
		if mode == "inline" {
			args["include_snippet"] = true
		}
		if mode == "passages" || mode == "auto" {
			args["evidence"] = mode + "_v1"
		}
		var got TaskContextOutput
		callTaskTool(t, cs, "get_task_context", args, &got)
		checkBudget(t, got, got.BudgetUsed, budget)
		return got
	}
	for _, mode := range []string{"default", "inline", "passages", "auto"} {
		got := ask("Which version of Dock is pinned?", mode, 200)
		if got.Truncated || len(got.Matches) != 2 || len(got.Symbols)+len(got.Tests)+len(got.Calls) != 0 {
			t.Errorf("%s: ambiguous settings: %+v", mode, got)
		}
		got = ask("Where is DOCK_VERSION pinned in Dockerfile.audit?", mode, 100)
		if len(got.Matches) != 1 || got.Matches[0].Path != "Dockerfile.audit" || got.Matches[0].Line != 1 || got.Matches[0].Text != "ARG DOCK_VERSION=1.1.0" || got.Truncated {
			t.Errorf("%s: lost exact path: %+v", mode, got)
		}
		got = ask(`Find "ARG DOCK_VERSION=" in Dockerfile.audit`, mode, 100)
		if len(got.Matches) != 1 || got.Matches[0].Path != "Dockerfile.audit" || got.Matches[0].Kind != "setting" {
			t.Errorf("%s: lost quoted declaration scope: %+v", mode, got)
		}
		got = ask("What Dock version is pinned in Dockerfile.absent?", mode, 100)
		if len(got.Matches)+len(got.Symbols) != 0 || len(got.Notes) == 0 {
			t.Errorf("%s: broadened missing file: %+v", mode, got)
		}
		got = ask("Which version of Dock is pinned?", mode, 32)
		if !got.Truncated || len(got.Matches) != 0 {
			t.Errorf("%s: split or omitted evidence without notice: %+v", mode, got)
		}
	}
	got := ask("Where is updateDockVersion defined?", "inline", 200)
	if len(got.Matches) > 0 || len(got.Symbols) != 1 || got.Symbols[0].Symbol != "updateDockVersion" {
		t.Errorf("intercepted definition: %+v", got)
	}
}

func TestSettingsUseLiveFilesAndDoNotNeedAnIndexedLanguage(t *testing.T) {
	a := passageApp(t, map[string]string{"app.json": `{"gateway":{"listenPort":9102}}`})
	in := TaskContextInput{Task: "Which listen port is configured for the gateway in app.json?"}
	for _, port := range []string{"9102", "8207"} {
		want := `"listenPort":` + port
		if err := os.WriteFile(filepath.Join(a.Git.Worktree, "app.json"), []byte(`{"gateway":{`+want+`}}`), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := GetTaskContext(t.Context(), a, in)
		if err != nil || len(got.Matches) != 1 || got.Matches[0].Text != want || got.Matches[0].Scope != "gateway" {
			t.Fatalf("wrong live value for %s: %+v, %v", port, got, err)
		}
	}
}

func TestSettingsHonorRepositoryRoutingAndGitIgnores(t *testing.T) {
	_, first, second, a := servedGraphFixture(t, true)
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(first, "Dockerfile", "ARG SENDER_VERSION=3\n")
	write(second, "Dockerfile", "ARG SENDER_VERSION=2\n")
	write(first, ".gitignore", "Dockerfile.sandbox\n")
	write(first, "Dockerfile.sandbox", "ARG SENDER_VERSION=8\n")
	all, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "What sender version is pinned?"})
	if err != nil || len(all.Matches) != 2 || all.Matches[0].Repo == "" || all.Matches[0].Repo == all.Matches[1].Repo {
		t.Fatalf("mixed repositories: %+v %v", all, err)
	}
	for _, match := range all.Matches {
		if strings.Contains(match.Text, "8") {
			t.Fatal("ignored file surfaced")
		}
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Which sender version is pinned?", Repo: match.Repo})
		if err != nil || len(got.Matches) != 1 || got.Matches[0].Text != match.Text {
			t.Errorf("selector %q: %+v %v", match.Repo, got, err)
		}
	}
}

func TestSettingExplanationsRequireVerifiedFilesAndMatchingTopics(t *testing.T) {
	a := passageApp(t, map[string]string{
		"Dockerfile.api": "ARG DOCK_VERSION=2.5.0\nARG NOTARY_VERSION=3\n",
		"Dockerfile.dev": "ARG DOCK_VERSION=1.1.0\n",
		"main.go":        "package shop\nfunc Main() {}\n",
	})
	decisions := []RecordMemoryInput{
		{Title: "Dock production pin", Body: "The previous 2.4.0 build broke retries.", Files: []string{"Dockerfile.api"}},
		{Title: "Other version pin", Body: "The notary dependency uses the local catalog.", Files: []string{"Dockerfile.api"}},
		{Title: "Dock developer pin", Body: "Keep tooling compatible with older clients.", Files: []string{"Dockerfile.dev"}},
		{Title: "Dock production API", Body: "Change the default export.", Files: []string{"Dockerfile.api"}, Symbols: []string{"Main"}},
		{Title: "Dock production version", Body: "The roadmap may include a new version."},
	}
	var wanted string
	for i, decision := range decisions {
		decision.Kind = "decision"
		got, err := recordMemory(t.Context(), a, decision)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			wanted = got.ID
		}
	}
	ask := func(task string, budget int) TaskContextOutput {
		t.Helper()
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, TokenBudget: budget})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, got, got.BudgetUsed, budget)
		return got
	}
	const q = "Why is the Dock version pinned in Dockerfile.api?"
	got := ask(q, 250)
	if len(got.Matches) != 1 || got.Matches[0].Text != "ARG DOCK_VERSION=2.5.0" || len(got.Memories) != 1 ||
		got.Memories[0].ID != wanted || got.Memories[0].For != "Dockerfile.api" || !strings.Contains(got.Memories[0].Caveat, "Historical") {
		t.Fatalf("expected only the relevant historical decision after current evidence: %+v", got)
	}
	for _, input := range []struct {
		task         string
		budget, want int
	}{
		{q, 32, 0},
		{q, 65, 1},
		{"What version of Dock is used in Dockerfile.api?", 250, 1},
		{"Why is the Dock version pinned in Dockerfile.missing?", 250, 0},
	} {
		if page := ask(input.task, input.budget); len(page.Matches) != input.want || len(page.Memories) != 0 {
			t.Errorf("%s: wrong visibility or history %+v", input.task, page)
		}
	}
	if err := os.Remove(filepath.Join(a.Git.Worktree, "Dockerfile.api")); err != nil {
		t.Fatal(err)
	}
	if got := ask(q, 250); len(got.Matches)+len(got.Memories) != 0 {
		t.Errorf("used history after deletion: %+v", got)
	}
	var shown int
	if err := a.Store.DB.QueryRow(`SELECT sum(recall_count) FROM memories`).Scan(&shown); err != nil || shown != 1 {
		t.Errorf("accounting included undisplayed history: %d %v", shown, err)
	}
}

func TestSettingDecisionsDistinguishTheSameKeyInOneFile(t *testing.T) {
	a := passageApp(t, map[string]string{"app.json": `{"west":{"retryCount":3},"east":{"retryCount":8}}`})
	var east string
	for _, record := range []struct{ title, body string }{
		{"West retry count", "The gateway for the outer islands is inexpensive."},
		{"Retry count", "Prefer exponential backoff for inbound operations."},
		{"East retry count", "The mountain tunnel has frequent radio outages."},
	} {
		saved, err := recordMemory(t.Context(), a, RecordMemoryInput{Kind: "decision", Title: record.title, Body: record.body, Files: []string{"app.json"}})
		if err != nil {
			t.Fatal(err)
		}
		if saved.Reinforced {
			t.Fatalf("Unexpected deduplication: %+v", saved)
		}
		east = saved.ID
	}
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Why is the east retry count set in app.json?"})
	if err != nil || len(got.Matches) != 1 || got.Matches[0].Scope != "east" || len(got.Memories) != 1 || got.Memories[0].ID != east {
		t.Fatalf("shared file or key treated as sufficient: %+v %v", got, err)
	}
}

func TestTaskConnectsSettingsOnlyToVerifiedReferences(t *testing.T) {
	a := passageApp(t, map[string]string{
		"env/Dockerfile.west": "ARG QUEUE_VERSION=3\nENV RETRY_LIMIT=9\n",
		"env/Dockerfile.east": "ARG QUEUE_VERSION=2\n",
		"tests/test_images.py": `def test_east_queue():
    data = open("env/Dockerfile.east").read()
    assert "QUEUE_VERSION=2" in data

def test_west_queue():
    data = open("env/Dockerfile.west").read()
    assert "QUEUE_VERSION=3" in data
`,
		"src/lib.rs": `fn retry_limit() -> u32 {
    // RETRY_LIMIT used to be unconditional
    let fallback = std::env::var("OLD_RETRY_LIMIT");
    std::env::var("RETRY_LIMIT").unwrap_or(fallback.unwrap()).parse().unwrap()
}
`,
	})
	ask := func(task string, budget int) TaskContextOutput {
		t.Helper()
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, TokenBudget: budget})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, got, got.BudgetUsed, budget)
		return got
	}
	const test = "Which test checks the Queue version pinned in env/Dockerfile.west?"
	const read = "Where is RETRY_LIMIT set and what reads it?"
	for _, c := range []struct {
		task, kind, path, text string
		line                   int
	}{
		{test, "test_reference", "tests/test_images.py", `assert "QUEUE_VERSION=3" in data`, 7},
		{read, "reference", "src/lib.rs", `std::env::var("RETRY_LIMIT").unwrap_or(fallback.unwrap()).parse().unwrap()`, 4},
		{"Which function reads RETRY_LIMIT and in which file?", "reference", "src/lib.rs", `std::env::var("RETRY_LIMIT").unwrap_or(fallback.unwrap()).parse().unwrap()`, 4},
	} {
		got := ask(c.task, 200)
		if len(got.Matches) != 2 || got.Matches[0].Kind != "setting" || len(got.Tests) != 0 {
			t.Fatalf("want declaration and textual reference: %+v", got)
		}
		m := got.Matches[1]
		if m.Kind != c.kind || m.Path != c.path || m.Line != c.line || m.Text != c.text || m.Symbol == "" {
			t.Errorf("incorrect evidence: %+v", got)
		}
		if page := ask(c.task, 58); len(page.Matches) != 1 || !page.Truncated {
			t.Errorf("lost primary evidence or returned partial reference: %+v", page)
		}
	}
	if err := os.WriteFile(filepath.Join(a.Git.Worktree, "tests/test_images.py"), []byte("# removed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if page := ask(test, 200); len(page.Matches) != 1 {
		t.Errorf("stale test reported: %+v", page)
	}
	if page := ask("Which test checks the Queue version pinned in env/Dockerfile.missing?", 200); len(page.Matches) != 0 {
		t.Errorf("unanchored test reported: %+v", page)
	}
}

func TestSettingQuestionDoesNotTriggerAnIndex(t *testing.T) {
	a := passageApp(t, map[string]string{
		"global.json":        `{"sdk":{"version":"10.0.100"}}`,
		"nested/global.json": `{"sdk":{"version":"8.0.100"}}`,
	})
	wt := a.Git.Worktree
	if err := os.WriteFile(filepath.Join(wt, "worker.go"), []byte("package worker\nfunc Start() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file  string
		count int
	}{{"global.json", 2}, {"./global.json", 1}} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "Which .NET SDK version is specified in " + tc.file + "?"})
		if err != nil || got.Truncated || len(got.Matches) != tc.count || got.Matches[0].Text != `"version":"10.0.100"` {
			t.Fatalf("scope %q: %+v %v", tc.file, got, err)
		}
	}
	if indexed, _, err := a.Graph.IndexedSymbols(t.Context(), wt, true, nil); err != nil || indexed {
		t.Fatalf("a manifest lookup built a code index: %t %v", indexed, err)
	}
}

func TestTaskDistinguishesAKeyReferenceFromItsDeclaration(t *testing.T) {
	a := passageApp(t, map[string]string{
		"frame.py":     "def frame_size():\n    return int(os.getenv('FRAME_SIZE'))\n",
		"elsewhere.py": "def unrelated():\n    return None\n",
	})
	ask := func(task string) TaskContextOutput {
		t.Helper()
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: "auto_v1"})
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	got := ask("The renderer cannot handle blank FRAME_SIZE after a restart. Which conversion fails?")
	if len(got.Symbols) != 1 || got.Symbols[0].Symbol != "frame_size" || !strings.Contains(got.Symbols[0].Snippet, "int(os.getenv('FRAME_SIZE'))") || len(got.Matches) != 0 {
		t.Fatalf("missing source for the key reference: %+v", got)
	}
	for _, q := range []string{"Where is FRAME_SIZE defined?", "Which function reads FRAME_SIZE in missing.py?"} {
		got := ask(q)
		if len(got.Symbols)+len(got.Matches) != 0 {
			t.Errorf("%s: wrong scope or reference used as a declaration: %+v", q, got)
		}
	}
}

func TestTentativeSettingsDeferToCodeForUnrelatedDeclarations(t *testing.T) {
	a := passageApp(t, map[string]string{
		"gateway.py":   "def find_backend_port(port):\n    while busy(port):\n        port += 1\n    return port\n\ndef default_send_window(size):\n    return size or 100\n",
		"package.json": `{"devDependencies":{"@gateway/backend-tools":"^0.2.0"},"scripts":{"backend":"serve"}}`,
		"app.yaml":     "gateway:\n  backend_port: 8900\n",
		"openapi.yaml": "responses:\n  example:\n    send_window: 1024\n",
	})
	for _, tc := range []struct{ question, symbol string }{
		{"How does a gateway find a backend port if the port is busy?", "find_backend_port"},
		{"Where is the default send window chosen?", "default_send_window"},
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.question, Evidence: "auto_v1"})
		if err != nil {
			t.Fatal(err)
		}
		if len(got.Matches) != 0 || len(got.Symbols) == 0 || got.Symbols[0].Symbol != tc.symbol {
			t.Errorf("%s: wrong evidence: %+v", tc.question, got)
		}
	}
}
