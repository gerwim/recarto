package retrieval

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/graph"
)

func TestWithInput(t *testing.T) {
	const init = "quota := read()"
	const control = "if quota <= 0 {\n\treturn denied\n}"
	const sep = "\n    "
	const text = init + sep + control
	const base = 517
	start := len(init) + len(sep)
	d := graph.SourceDefinition{Text: text, StartByte: base, StartLine: 30, Statements: []graph.StatementSpan{
		{Start: 0, End: len(init), Line: 30},
		{Start: start, End: len(text), Line: 31, Control: true, Input: "quota"},
	}}
	a := Passage{Index: 2, StartByte: base, StartLine: 30, EndLine: 30, Text: init, Excerpt: true}
	b := Passage{Index: 2, StartByte: base + start, StartLine: 31, EndLine: 33, Text: control, Excerpt: true}
	both := Passage{Index: 2, StartByte: base, StartLine: 30, EndLine: 33, Text: text, Excerpt: true}
	query := Interpret("When does the quota cause a denied response?", nil)
	for _, p := range []Passage{a, b, both} {
		if got := query.WithInput(p, d); got != both {
			t.Errorf("incomplete result %+v for %+v", got, p)
		}
	}
	if got := Interpret("What's the quota?", nil).WithInput(a, d); got != a {
		t.Errorf("added unrelated decision %+v", got)
	}
	if got := Interpret("When is access denied?", nil).WithInput(b, d); got != b {
		t.Errorf("added unrelated input %+v", got)
	}
	d.Statements[0].FollowsGuard = true
	if got := query.WithInput(b, d); got != b {
		t.Errorf("separated a fallthrough result from its guard %+v", got)
	}
	d.Text += strings.Repeat(" ", 900)
	d.Statements[1].End = len(d.Text)
	if got := query.WithInput(a, d); got != a {
		t.Errorf("appended oversized control")
	}
}

func TestWithInputIncludesAssignmentForExplicitResult(t *testing.T) {
	const init = "delay := options()"
	const result = "return wait(delay)"
	const text = init + "\n" + result
	start := len(init) + 1
	d := graph.SourceDefinition{Text: text, StartLine: 30, Statements: []graph.StatementSpan{
		{End: len(init), Line: 30},
		{Start: start, End: len(text), Line: 31, Input: "delay"},
	}}
	p := Passage{StartByte: start, StartLine: 31, EndLine: 31, Text: result, Excerpt: true}
	q := Interpret("How long to wait for the delay?", nil)
	if got := q.WithInput(p, d); got.Text != text || got.StartByte != 0 || got.StartLine != 30 || got.EndLine != 31 {
		t.Errorf("missing delay assignment: %+v", got)
	}
	first := Passage{StartLine: 30, EndLine: 30, Text: init, Excerpt: true}
	if got := q.WithInput(first, d); got != first {
		t.Errorf("extended past the assignment: %+v", got)
	}
}
