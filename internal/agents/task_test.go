package agents

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/graph"
)

func TestTaskClues(t *testing.T) {
	clues := graph.ParseTask("Fix CheckoutClient and CheckoutClient. See src/lib.rs, Calc::add_one, getUser() and `flush`.")
	names, files := clues.Names, clues.Files
	if !slices.Equal(names, []string{"CheckoutClient", "Calc.add_one", "getUser", "flush"}) ||
		!slices.Equal(files, []string{"src/lib.rs"}) {
		t.Fatalf("names %q files %q", names, files)
	}
	for _, prompt := range []string{
		"Thanks, keep going.", "Explain `the ticket lifecycle`.", "", "/clear FooBar", "why does the server crash?", "../outside.go",
		"Fix FooBar " + strings.Repeat("x", maxPromptBytes),
		"Fix FooBar using https://person:veryprivatepass123@internal.corp",
	} {
		if HasTaskClues(prompt) {
			t.Errorf("should skip prompt of length %d", len(prompt))
		}
	}
}

func TestTaskCluesDistinguishFilesAndCalls(t *testing.T) {
	clues := graph.ParseTask(`Check Worker.Go(), Clock::go and w::rs. Compare .\src\server.go:3 and src/server.go.`)
	names, files := clues.Names, clues.Files
	if !slices.Equal(names, []string{"Worker.Go", "Clock.go", "w.rs"}) || !slices.Equal(files, []string{"src/server.go"}) {
		t.Fatalf("names %q files %q", names, files)
	}
	for _, s := range []string{`..\outside.go`, `C:\other\main.go`, `/tmp/main.go`, `./src/../../outside.cs`} {
		if HasTaskClues(s) {
			t.Errorf("treated external path %q as a task clue", s)
		}
	}
}

func TestTaskHintIsBoundedPrivateAndDeduplicated(t *testing.T) {
	a := newTestApp(t, "main")
	indexWidgetBug(t, a)
	ev := Event{Kind: KindTaskContext, SessionID: "one", Prompt: "Fix Widget() without revealing MySecretDetail"}
	ctx := context.Background()
	hint := func() string {
		t.Helper()
		res, err := Handle(ctx, a, ev)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Context) > maxTaskHint || strings.Contains(res.Context, "MySecretDetail") || res.Block {
			t.Fatalf("invalid task hook result: %+v", res)
		}
		return res.Context
	}
	got := hint()
	if !strings.Contains(got, "widget.go:3") || !strings.Contains(got, "Widget overflow") {
		t.Fatalf("missing location or note: %q", got)
	}
	ev.Prompt = "More on `Widget` please"
	if got := hint(); got != "" {
		t.Fatalf("same facts repeated: %q", got)
	}
	keys, err := a.Ledger.Metrics(ctx, conversation(ev), "")
	if err != nil || len(keys) == 0 || strings.Contains(strings.Join(keys, " "), "MySecretDetail") {
		t.Fatalf("unexpected ledger keys: %v %v", keys, err)
	}
	ev.AgentID = "child"
	if got := hint(); !strings.Contains(got, "Widget overflow") {
		t.Fatalf("different conversation missed hint: %q", got)
	}
	ev.SessionID = "two"
	a.Features = features.Set{features.MemoryTools: false}
	if got := hint(); !strings.Contains(got, "widget.go:3") || strings.Contains(got, "overflow") {
		t.Fatalf("memory off: %q", got)
	}
	ev.SessionID = "three"
	for _, f := range []*features.Feature{features.TaskContext, features.GraphTools} {
		a.Features = features.Set{f: false}
		if got := hint(); got != "" {
			t.Errorf("hint with %s disabled: %q", f.Key, got)
		}
	}
}

func TestTaskHintUsesLiteralSuffixAndFile(t *testing.T) {
	a := newTestApp(t, "main")
	indexSource(t, a, "lib.rs", "mod core { struct Foo; impl Foo { fn get_x() {} } struct Bar; impl Bar { fn get_x() {} } }")
	for _, tc := range []struct{ prompt, want, absent string }{
		{"Investigate Foo::get_x", "Foo.get_x", "Bar.get_x"},
		{"Investigate foo::get_x", "", "get_x"},
		{"Read lib.rs", "lib.rs:1", "outside.rs"},
		{"What about this?", "", "Recarto"},
	} {
		got, err := Handle(context.Background(), a, Event{Kind: KindTaskContext, Prompt: tc.prompt})
		if err != nil || !strings.Contains(got.Context, tc.want) || strings.Contains(got.Context, tc.absent) {
			t.Errorf("%s: %q, %v", tc.prompt, got.Context, err)
		}
	}
}

func TestTaskTypeHintShowsOnlyResolvedResults(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := t.Context()
	src := []byte("interface Reporter {}\nclass Sender : Reporter {}\nclass Unknown : ExternalReporter {}\n")
	if err := a.Graph.ReindexFileIncremental(ctx, a.Git.Worktree, "report.cs", src, 2, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ prompt, want string }{
		{"Where is Reporter defined?", "Reporter  report.cs:1"},
		{"Which classes implement Reporter?", "Sender  report.cs:2"},
		{"What does Sender implement?", "Reporter  report.cs:1"},
		{"Which classes implement ExternalReporter?", ""},
		{"What does Unknown extend?", ""},
	} {
		got, err := Handle(ctx, a, Event{Kind: KindTaskContext, Prompt: tc.prompt})
		if err != nil || tc.want == "" && got.Context != "" || !strings.Contains(got.Context, tc.want) {
			t.Errorf("%s: %q, %v", tc.prompt, got.Context, err)
		}
	}
}

func TestTaskHookRespectsTestExclusion(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := t.Context()
	for path, declaration := range map[string]string{"queue.go": "SubmitJob", "queue_test.go": "TestSubmitJob"} {
		src := []byte("package jobs\nfunc " + declaration + "() {}\n")
		if err := a.Graph.ReindexFileIncremental(ctx, a.Git.Worktree, path, src, 2, int64(len(src))); err != nil {
			t.Fatal(err)
		}
	}
	got, err := Handle(ctx, a, Event{Kind: KindTaskContext, Prompt: "Review SubmitJob and TestSubmitJob. Exclude tests."})
	if err != nil || !strings.Contains(got.Context, "SubmitJob") || strings.Contains(got.Context, "TestSubmitJob") {
		t.Errorf("scope: %q, %v", got.Context, err)
	}
}
