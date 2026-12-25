package mcp

import (
	"slices"
	"strings"
	"testing"
)

func TestTaskAutoChoosesSourceOnlyForBehavior(t *testing.T) {
	a := passageApp(t, map[string]string{"fees.rs": `fn charge(units: i32) -> i32 {
    if units <= 17 { return 0; }
    125
}
pub fn dock_fee(units: i32, member: bool) -> i32 {
    if !member { return 0; }
    charge(units)
}
fn account() { dock_fee(18, true); }`})
	cs := connect(t, a)
	ask := func(q string) TaskContextOutput {
		t.Helper()
		var got TaskContextOutput
		callTaskTool(t, cs, "get_task_context", map[string]any{"task": q, "evidence": "auto_v1"}, &got)
		checkBudget(t, got, got.BudgetUsed, 550)
		return got
	}
	for _, q := range []string{"dock_fee", "Where is dock_fee defined?", "Who calls dock_fee?", "fees.rs"} {
		got := ask(q)
		if len(got.Symbols) == 0 || slices.ContainsFunc(got.Symbols, func(r TaskSymbol) bool { return r.Snippet != "" || r.Excerpt != "" }) {
			t.Errorf("%q: expected locations: %+v", q, got)
		}
		if strings.HasPrefix(q, "Who") && (len(got.Calls) != 1 || got.Calls[0].Caller != "account") {
			t.Errorf("caller evidence: %+v", got)
		}
	}
	for _, q := range []string{"What does dock_fee return for 18 units as a member?", "In dock_fee, what fee do 18 units cost?"} {
		got := ask(q)
		if len(got.Symbols) != 2 || len(got.Calls) != 1 || !strings.Contains(got.Symbols[0].Snippet, "if !member") || !strings.Contains(got.Symbols[1].Snippet, "units <= 17") || got.Calls[0].Callee != "charge" {
			t.Errorf("%q: missing a condition or its connection: %+v", q, got)
		}
	}
	if got := ask("Show me the implementation of dock_fee"); len(got.Symbols) != 1 || !strings.Contains(got.Symbols[0].Snippet, "charge(units)") {
		t.Errorf("explicit source: %+v", got)
	}
	if got := ask("Where is missing_dock_fee defined?"); len(got.Symbols) > 0 || len(got.Notes) == 0 {
		t.Errorf("invented substitute: %+v", got)
	}
	if _, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "dock_fee", IncludeSnippet: true, Evidence: "auto_v1"}); err == nil {
		t.Error("accepted incompatible source modes")
	}
}

func TestTaskAutoShowsNamedEditTarget(t *testing.T) {
	a := passageApp(t, map[string]string{"frame.go": "package frames\nfunc FrameSize(n int) int { if n < 1 { return 64 }; return n }"})
	for _, tc := range []struct {
		task   string
		source bool
	}{
		{"Change FrameSize to use 128 as its default.", true},
		{"Please update FrameSize to return zero for negative inputs.", true},
		{"Modify `FrameSize` to validate the input.", true},
		{"Update docs for FrameSize", false},
		{"FrameSize", false},
		{"Where is FrameSize defined?", false},
		{"Show recent changes to FrameSize", false},
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.task, Evidence: "auto_v1"})
		if err != nil || len(got.Symbols) != 1 || strings.Contains(got.Symbols[0].Snippet, "return 64") != tc.source {
			t.Errorf("%s: %+v, %v", tc.task, got, err)
		}
	}
}

func TestTaskAutoDestinationAndNavigation(t *testing.T) {
	a := passageApp(t, map[string]string{"frame.go": `package frames
func SeekFrame(offset int) int {
	if offset < 0 { return 64 }
	return offset
}
func Reset() int { return SeekFrame(-1) }
`})
	for _, tc := range []struct {
		task   string
		source bool
	}{
		{"Where does `SeekFrame` start when the offset is negative?", true},
		{"Please tell me where SeekFrame is defined", false},
		{"Where does SeekFrame start if the offset is negative?", true},
		{"Where does SeekFrame look first and what happens for a negative offset?", true},
		{"Where does SeekFrame live?", false},
		{"Where is SeekFrame called when resetting?", false},
		{"Where is SeekFrame defined and who calls it?", false},
	} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: tc.task, Evidence: "auto_v1"})
		if err != nil || len(got.Symbols) == 0 || strings.Contains(got.Symbols[0].Snippet, "return 64") != tc.source {
			t.Errorf("%s: %+v, %v", tc.task, got, err)
		}
	}
}

func TestTaskAutoKeepsCallersAndTestsOnThePage(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"frames.go": `package codec
func DecodeFrame(n int) int { return n >> 1 }
func VerifyFrame(n int) bool { return n != 0 }
func IngestFrame(n int) bool {
    n = DecodeFrame(n)
    return VerifyFrame(n)
}`,
		"frames_test.go": "package codec\nfunc TestIngestFrame() { IngestFrame(0) }\n",
	})
	for _, budget := range []int{32, 52, 84, 108, 136, 157, 201, 246, 320, 550} {
		got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: frameQuestion, TokenBudget: budget, Evidence: "auto_v1"})
		if err != nil {
			t.Fatalf("budget %d: %v", budget, err)
		}
		checkBudget(t, got, got.BudgetUsed, budget)
		visible := map[string]TaskSymbol{}
		for _, s := range got.Symbols {
			if _, ok := visible[s.Symbol]; ok {
				t.Errorf("duplicate: %+v", s)
			}
			visible[s.Symbol] = s
		}
		for _, site := range got.Calls {
			caller := visible[site.Caller]
			start := caller.StartLine
			if start == 0 {
				start = caller.Line
			}
			end := caller.EndLine
			if end == 0 {
				end = start + strings.Count(caller.Snippet, "\n")
			}
			if visible[site.Callee].Symbol == "" || caller.Path != site.Path || site.Line < start || site.Line > end ||
				!strings.Contains(caller.Snippet+caller.Excerpt, site.Callee+"(") {
				t.Errorf("budget %d: unsupported edge %+v in %+v", budget, site, got)
			}
		}
		for _, test := range got.Tests {
			if visible[test.For].Symbol == "" {
				t.Errorf("unattached test %+v", test)
			}
		}
		if budget == 550 && (len(got.Calls) != 2 || len(got.Symbols) != 3) {
			t.Errorf("lost verified steps: %+v", got)
		}
	}
}

func TestTaskAutoRefusesToGuessOverloads(t *testing.T) {
	a := passageApp(t, map[string]string{"Cart.cs": "class Cart { int Price(int n) { return 100; } int Price(string n) { return 0; } }"})
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How does Cart.Price() calculate an amount?", Evidence: "auto_v1"})
	if err != nil || len(got.Symbols) != 2 || len(got.Notes) == 0 || got.Symbols[0].Ref == got.Symbols[1].Ref {
		t.Fatalf("lost narrowing instructions: %+v %v", got, err)
	}
	for _, s := range got.Symbols {
		if s.Snippet != "" || s.Excerpt != "" {
			t.Errorf("guessed a body: %+v", s)
		}
	}
}

func TestTaskRanksSourceBeforeCuttingThePage(t *testing.T) {
	a := passageApp(t, map[string]string{"redirect.go": `package redirect
func RedirectA(status int) string { return "a" }
func RedirectB(status int) string { return "b" }
func RedirectC(status int) string { return "c" }
func RedirectD(status int) string { return "d" }
func RedirectE(status int) string { return "e" }
func RedirectF(status int) string {
    if status == 301 { return "GET" }
    return "POST"
}`})
	ctx := t.Context()
	for _, mode := range []string{"auto_v1", "passages_v1"} {
		in := TaskContextInput{Task: "What method replaces POST on redirect status 301?", Evidence: mode}
		req := planTask(in, true)
		repos, err := req.contextRepos(ctx, a)
		if err != nil {
			t.Fatal(err)
		}
		hits, err := a.Graph.Search(ctx, a.Git.Worktree, "redirect", "", "", taskSymbolLimit+1)
		if err != nil {
			t.Fatal(err)
		}
		matches := taskParts{hits}.merge(repos, rankedTask)
		if len(matches) != taskSymbolLimit+1 {
			t.Fatalf("expected six redirect handlers, got %d", len(matches))
		}
		// Isolate the page boundary from the graph's ranking.
		for i, m := range matches {
			if m.hit.Name == "RedirectF" {
				matches[i], matches[taskSymbolLimit] = matches[taskSymbolLimit], matches[i]
				break
			}
		}
		plan := passagePlan{taskRequest: req, repos: repos, policy: passagePolicies[mode], budget: 550}
		got, err := plan.assemble(ctx, a, TaskContextOutput{Truncated: true}, matches)
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, got, got.BudgetUsed, 550)
		count := len(got.Symbols)
		if !got.Truncated || count == 0 || count > taskSymbolLimit || mode == "auto_v1" && count < taskSymbolLimit ||
			!strings.Contains(got.Symbols[0].Snippet+got.Symbols[0].Excerpt, "status == 301") {
			t.Errorf("%s: %+v", mode, got)
		}
	}
}

func TestTaskAutoShowsFinalizerWithVerifiedCall(t *testing.T) {
	const calculation = "return units * 17;"
	const charge = "if (units > 0) charge(units);"
	a := passageApp(t, map[string]string{"usage.ts": `function charge(units: number) {
    ` + calculation + `
}
export function settle_account(units: number) {
    try {
        // ` + strings.Repeat("padding ", 300) + `
        send(units);
    } finally {
        ` + charge + `
    }
}`})
	var got TaskContextOutput
	callTaskTool(t, connect(t, a), "get_task_context", map[string]any{
		"task": "How does settle_account calculate the charge for units?", "evidence": "auto_v1",
	}, &got)
	checkBudget(t, got, got.BudgetUsed, 550)
	if len(got.Symbols) != 2 || !strings.HasPrefix(got.Symbols[0].Excerpt, "finally") ||
		!strings.Contains(got.Symbols[0].Excerpt, charge) || got.Symbols[0].StartLine != 8 ||
		!strings.Contains(got.Symbols[1].Snippet, calculation) || len(got.Calls) != 1 || got.Calls[0].Line != 9 {
		t.Errorf("missing cleanup condition, call or implementation: %+v", got)
	}
}

func TestTaskAutoRankedWhereIncludesSourceAndPreservesLocations(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"redirect.go": `package redirect
func DefaultRedirectStatus(code int) int {
	if code == 0 {
		return 302
	}
	return code
}
func RedirectStatus(path string) string { return path }
func RedirectTargetStatus(path string) string { return path }
`,
	})
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{
		Task:        "Where is the default redirect status code chosen?",
		Evidence:    "auto_v1",
		TokenBudget: 550,
	})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, got, got.BudgetUsed, 550)
	if len(got.Symbols) != 3 || !strings.Contains(got.Symbols[0].Snippet+got.Symbols[0].Excerpt, "return 302") ||
		got.Symbols[1].Snippet != "" || got.Symbols[2].Snippet != "" {
		t.Fatalf("expected leading source and ranked location alternatives, got %+v", got)
	}
}
