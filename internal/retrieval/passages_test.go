package retrieval

import (
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/graph"
)

func TestInterpretKeepsResidualFacts(t *testing.T) {
	q := Interpret("Please explain. When does \x60Cache::Get\x60 use GetCounts on error 429 and wait 2 seconds?", []string{"Cache.Get"})
	want := []string{"use", "get", "counts", "error", "429", "wait", "2", "seconds"}
	if !slices.Equal(q.residual, want) || q.numbers.count() != 2 {
		t.Errorf("residual %v, number count %d", q.residual, q.numbers.count())
	}
	if len(Interpret(strings.Repeat("retry ", 256), nil).residual) != 1 {
		t.Fatal("duplicate terms survive")
	}
}

func body(text string) Candidate {
	return Candidate{Definition: graph.SourceDefinition{Text: text, StartLine: 7}}
}
func raw(p Passage) int { return len(p.Text) }

func TestSelectGuardsAndExactCost(t *testing.T) {
	const guard = "if throttled {\n return quotaError\n}"
	const stmt = "send()"
	text := "func submit() {\n" + strings.Repeat("// padding\n", 50) + guard + "\n" + stmt + "\n}"
	c := body(text)
	start := strings.Index(text, guard)
	last := strings.Index(text, stmt)
	c.Definition.Statements = []graph.StatementSpan{
		{Start: start, End: start + len(guard), Line: 58, Control: true},
		{Start: last, End: last + len(stmt), Line: 61},
	}
	q := Interpret("when is a quota error returned?", nil)
	cost := func(p Passage) int { return 12 + len(p.Text) }
	got := Select(q, []Candidate{c}, len(guard)+12, cost)
	if len(got) != 1 || !got[0].Excerpt || got[0].Text != guard || got[0].StartLine != 58 || got[0].EndLine != 60 {
		t.Fatalf("want complete guard with absolute lines, got %+v", got)
	}
	if got = Select(q, []Candidate{c}, len(guard)+11, cost); len(got) != 0 {
		t.Errorf("selected unsupported or over-budget fragment: %+v", got)
	}
	c.Definition.Statements = nil
	if got = Select(q, []Candidate{c}, len(guard)+12, cost); len(got) != 0 {
		t.Error("invented a range without syntax")
	}
}

func TestSelectAnchorAndComplement(t *testing.T) {
	q := Interpret("When does \x60Submit\x60 encounter a throttle, and where does the retry delay come from?", []string{"Submit"})
	cs := []Candidate{body("if throttle { return wait() }"), body("return throttle"), body("return retryDelay")}
	cs[0].Origin = Subject
	cs[2].Origin = Callee
	cs[2].Calls = []Call{{Line: 7, StartByte: 21}}
	got := Select(q, cs, 100, raw)
	if len(got) != 2 || got[0].Index != 0 || got[1].Index != 2 {
		t.Fatalf("expected anchor and complementary body, got %+v", got)
	}
	if got = Select(q, cs, 30, raw); len(got) != 1 || got[0].Index != 0 {
		t.Errorf("anchor did not survive budget: %+v", got)
	}
	if got = Select(q, cs, 20, raw); len(got) != 0 {
		t.Error("substituted related body for missing anchor")
	}
	if got = Select(q, cs[:2], 100, raw); len(got) != 1 {
		t.Error("duplicate evidence in answer")
	}
}

func TestSelectPrefersSupportedLiteral(t *testing.T) {
	q := Interpret("Which header does the server send on status 409?", nil)
	cs := []Candidate{body("newHeader()"), body("if status == 409 { return cachedHeader }")}
	got := Select(q, cs, 100, raw)
	if len(got) != 1 || got[0].Index != 1 {
		t.Errorf("overlooked discriminating literal: %+v", got)
	}
}

func TestSelectUsesOnlyVisibleCalls(t *testing.T) {
	q := Interpret("When does SubmitQueue report a quota error?", []string{"SubmitQueue"})
	cs := []Candidate{body("return quotaError()"), body("return ErrLimit")}
	cs[0].Origin = Subject
	cs[0].Definition.StartByte = 80
	cs[1].Origin = Callee
	cs[1].Name = "quotaError"
	cs[1].Calls = []Call{{Line: 7, StartByte: 87, Confidence: "high"}}
	got := Select(q, cs, 120, raw)
	if len(got) != 2 || got[1].Index != 1 {
		t.Fatalf("omitted helper behind supported call: %+v", got)
	}
	cs[1].Calls[0].StartByte = 79
	if got = Select(q, cs, 120, raw); len(got) != 1 {
		t.Errorf("included helper for a different expression on the same line: %+v", got)
	}
	cs[1].Calls[0].StartByte = 80 + len(cs[0].Definition.Text)
	if got = Select(q, cs, 120, raw); len(got) != 1 {
		t.Errorf("included helper following the visible range: %+v", got)
	}
}

func TestSelectKeepsDistinctEvidenceAtEqualCoverage(t *testing.T) {
	const prefix = "func Process() {\n"
	const unrelated = "if quota { warn() }"
	const call = "quotaWindow(account)"
	const sameSizeDifferentTerms = "if retry { log() }"
	text := prefix + unrelated + "\n" + strings.Repeat("// unrelated context\n", 12) + call + "\n" + strings.Repeat("// other context\n", 20) + sameSizeDifferentTerms + "\n}"
	parent := body(text)
	parent.Origin = Subject
	for _, stmt := range []string{unrelated, call, sameSizeDifferentTerms} {
		start := strings.Index(text, stmt)
		parent.Definition.Statements = append(parent.Definition.Statements, graph.StatementSpan{
			Start: start, End: start + len(stmt), Line: 7 + strings.Count(text[:start], "\n"), Control: stmt != call,
		})
	}
	child := body("if status == 429 { retry() }")
	child.Origin, child.Name = Callee, "quotaWindow"
	child.Calls = []Call{{Line: 21, StartByte: strings.Index(text, call)}}
	q := Interpret("When does Process retry on quota status 429?", []string{"Process"})
	got := Select(q, []Candidate{parent, child}, 100, raw)
	if len(got) != 2 || got[0].Text != call || got[1].Index != 1 {
		t.Errorf("a different statement with equal lexical support displaced the call: %+v", got)
	}
}

// Fill the statement and query limits and every available outgoing slot.
// Overlapping terms yield many distinct runs even at a modest wire budget.
func largeQuery() (Query, []Candidate) {
	terms := strings.Fields("amount audit bill cancel charge client code copy create credit currency deadline deliver dispatch entry error expiry grace hold invoice job limit load lock order packet payer process quota retry server worker")
	q := Interpret(strings.Join(terms, " "), nil)
	var text strings.Builder
	var spans []graph.StatementSpan
	for i := range 256 {
		word := terms[i%len(terms)]
		start := text.Len()
		text.WriteString(word + "(request);\n")
		spans = append(spans, graph.StatementSpan{Start: start, End: text.Len() - 1, Line: i + 1})
	}
	base := graph.SourceDefinition{Text: text.String(), Statements: spans, StartLine: 1}
	candidates := []Candidate{{Origin: Subject, Definition: base}}
	for i := range 8 {
		candidates = append(candidates, Candidate{
			Definition: base, Name: terms[i], Origin: Callee,
			Calls: []Call{{StartByte: spans[i].Start, Line: i + 1}},
		})
	}
	return q, candidates
}

func TestSelectBoundsRenderingAndBreaksTiesDeterministically(t *testing.T) {
	q, candidates := largeQuery()
	var want []Passage
	for i := range 3 {
		rendered := 0
		got := Select(q, candidates, 1900, func(p Passage) int {
			rendered++
			return len(p.Text) + 32
		})
		if len(got) == 0 || rendered > 130*len(candidates) {
			t.Fatalf("kept %d passages after rendering %d variants", len(got), rendered)
		}
		if i == 0 {
			want = got
		} else if !slices.Equal(got, want) {
			t.Fatal("presentation depends on map iteration")
		}
	}
}

func BenchmarkSelectPassages(b *testing.B) {
	q, candidates := largeQuery()
	b.ReportAllocs()
	for b.Loop() {
		Select(q, candidates, 1900, raw)
	}
}

func TestSelectorPreservesCompleteNamedBehavior(t *testing.T) {
	const call = "quota := quotaFor(plan)"
	const result = "if quota <= used { return deny }\nreturn allow"
	primary := body(call + "\n" + result)
	primary.Origin = Subject
	primary.Definition.Statements = []graph.StatementSpan{
		{Start: 0, End: len(call), Line: 7},
		{Start: len(call) + 1, End: len(primary.Definition.Text), Line: 8, Control: true},
	}
	helper := body("if plan.trial { return 50 }; return plan.quota")
	helper.Origin, helper.Name = Callee, "quotaFor"
	helper.Calls = []Call{{Line: 7, StartByte: strings.Index(call, "quotaFor")}}
	q := Interpret("When does the trial plan deny a quota of 50?", nil)
	all := len(primary.Definition.Text) + len(helper.Definition.Text)
	for capacity := len(primary.Definition.Text); capacity <= all; capacity++ {
		got := Select(q, []Candidate{primary, helper}, capacity, raw)
		if len(got) == 0 || got[0].Text != primary.Definition.Text {
			t.Fatalf("capacity %d discarded a fitting decision for a helper: %+v", capacity, got)
		}
		if capacity == all && len(got) != 2 {
			t.Fatal("omitted the supporting policy when both fit")
		}
	}
}

func TestNumbersAreIndependentEvidence(t *testing.T) {
	for _, test := range []struct{ query, hit, miss string }{
		{"status 429", "code == 429", "retry429(limit)"},
		{"wait 2 seconds", "wait(2)", "ok2 := poll(1.2)"},
		{"rate 0.25", "fee = 0.25", "return 25 * n + 0"},
		{"address 10.1.0.4", "ip = '10.1.0.4'", "if i > 0 && i < 10"},
	} {
		q := Interpret(test.query, nil)
		m := matcher{q, make(map[string]coverage)}
		if q.numbers.count() != 1 || m.match(test.hit)&q.numbers == 0 || m.match(test.miss)&q.numbers != 0 {
			t.Errorf("%s: numeric query terms %v should match %q only", test.query, q.residual, test.hit)
		}
	}
}
