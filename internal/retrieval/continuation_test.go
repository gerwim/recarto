package retrieval

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/graph"
)

func TestFollowRequiresOneVisibleCallOnTheRequestedDetail(t *testing.T) {
	lines := []string{"discount := read()", "taxRate := lookup()", "total := charge(taxRate)", "if invalid { return 0 }", "return total + surcharge"}
	d := graph.SourceDefinition{Text: strings.Join(lines, "\n"), StartByte: 40, StartLine: 27}
	offset := 0
	for i, line := range lines {
		d.Statements = append(d.Statements, graph.StatementSpan{Start: offset, End: offset + len(line), Line: 27 + i, Control: i == 3, FollowsGuard: i == 4})
		offset += len(line) + 1
	}
	shown := Passage{Index: 1, StartByte: 40, Text: d.Text, StartLine: 27, EndLine: 31}
	call := func(i int, name string) graph.CalleeSite {
		start := 40 + d.Statements[i].Start + strings.Index(lines[i], name)
		return graph.CalleeSite{StartByte: start, Line: 27 + i, Targets: []graph.CalleeTarget{{Definition: graph.SearchResult{Name: name, NodeID: name}, Confidence: "high"}}}
	}
	get, bill := call(1, "lookup"), call(2, "charge")
	q := Interpret("How is total tax calculated?", nil)
	next, ok := q.Follow(d, shown, []graph.CalleeSite{get, bill})
	if !ok || next.Target.Name != "charge" || next.Site.Line != 29 || next.Focus.Index != 1 || next.Focus.StartLine != 28 || next.Focus.EndLine != 30 || next.Focus.Text != strings.Join(lines[1:4], "\n") {
		t.Fatalf("lost setup, call or guard: %+v", next)
	}
	extra := Interpret("How is total tax calculated with surcharge?", nil)
	if step, ok := extra.Follow(d, shown, []graph.CalleeSite{get, bill}); !ok || step.Focus != shown {
		t.Errorf("lost separate evidence: %+v", step)
	}
	ambiguous := bill
	ambiguous.Targets = append(ambiguous.Targets, get.Targets...)
	clipped := shown
	clipped.StartByte = 40 + d.Statements[3].Start
	clipped.StartLine = 30
	clipped.Text = strings.Join(lines[3:], "\n")
	for _, row := range []struct {
		reason, text string
		piece        Passage
		sites        []graph.CalleeSite
	}{
		{"callee name alone", "charge", shown, []graph.CalleeSite{bill}},
		{"ambiguous binding", "total", shown, []graph.CalleeSite{ambiguous}},
		{"equal support", "tax", shown, []graph.CalleeSite{get, bill}},
		{"multiple calls in statement", "total", shown, []graph.CalleeSite{bill, call(2, "taxRate")}},
		{"clipped caller", "total", clipped, []graph.CalleeSite{bill}},
		{"unrelated question", "shipping", shown, []graph.CalleeSite{bill}},
		{"nested control", "invalid", shown, []graph.CalleeSite{call(3, "return")}},
	} {
		if step, ok := Interpret(row.text, nil).Follow(d, row.piece, row.sites); ok {
			t.Errorf("%s followed %+v", row.reason, step)
		}
	}
}

func TestSupportingCallChecksVisibleStatementsAndEvidence(t *testing.T) {
	q := Interpret("When parsing a packet, are expired tickets allowed?", nil)
	shown := Passage{Index: 3, StartByte: 40, StartLine: 7, EndLine: 7, Text: "return validate(packet)"}
	site := Call{StartByte: 47, Line: 7}
	check := func(want bool, calls ...Candidate) {
		t.Helper()
		i, got, ok := q.SupportingCall(shown, Candidate{Name: "parse"}, calls)
		if ok != want || ok && (i != 0 || got != site) {
			t.Fatalf("got (%d,%+v,%t), want first target selected=%t", i, got, ok, want)
		}
	}
	helper := func(stmt string) Candidate {
		const head = "func validate(expired, tickets bool) bool {"
		d := graph.SourceDefinition{Text: head + stmt + "}", Statements: []graph.StatementSpan{{Start: len(head), End: len(head) + len(stmt)}}}
		return Candidate{Origin: Callee, FromLead: []Call{site}, Definition: d}
	}
	check(false, helper("return true")) // Only the signature matches.
	check(false, helper("return !expired"))
	match := helper("return !expired && tickets")
	check(true, match)
	check(false, match, match) // Two equally supported targets.
	match.FromLead[0].StartByte = shown.StartByte + len(shown.Text)
	check(false, match)
}

func TestSupportingCallDistinguishesAssignmentsToDifferentValues(t *testing.T) {
	q := Interpret("Where is the receipt number assigned?", nil)
	text := "tax = issue()\nnumber = issue()"
	shown := Passage{Index: 2, StartLine: 1, EndLine: 2, Text: text}
	first := Call{Line: 1, StartByte: 6}
	second := Call{Line: 2, StartByte: strings.LastIndex(text, "issue")}
	const body = "return nextNumber()"
	c := Candidate{Origin: Ranked, FromLead: []Call{first, second}, Definition: graph.SourceDefinition{
		Text: body, Statements: []graph.StatementSpan{{End: len(body)}},
	}}
	root := Candidate{Name: "receipt", Definition: graph.SourceDefinition{Text: text, Statements: []graph.StatementSpan{
		{End: strings.Index(text, "\n")}, {Start: strings.Index(text, "\n") + 1, End: len(text)},
	}}}
	if _, call, ok := q.SupportingCall(shown, root, []Candidate{c}); !ok || call != second {
		t.Fatalf("expected the assignment to number, got %+v, %t", call, ok)
	}
	root.Definition.Statements[1].Control = true
	if _, _, ok := q.SupportingCall(shown, root, []Candidate{c}); ok {
		t.Fatal("conditional expanded on the strength of its prefix alone")
	}
	root.Definition.Statements[1].Control = false
	c.Origin = Callee
	if _, _, ok := q.SupportingCall(shown, root, []Candidate{c}); ok {
		t.Fatal("only a ranked result can corroborate an already visible term")
	}
}
