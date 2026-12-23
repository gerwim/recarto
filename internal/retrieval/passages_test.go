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
	q = Interpret("Which user IDs?", nil)
	m := matcher{q, make(map[string]coverage)}
	if m.match("userID").count() != 2 || m.match("IDs").count() != 1 || m.match("ds") != 0 {
		t.Errorf("acronym coverage for %q", q.Residual())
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
	cs[2].FromLead = []Call{{Line: 7, StartByte: 21}}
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
	cs[1].FromLead = []Call{{Line: 7, StartByte: 87, Confidence: "high"}}
	got := Select(q, cs, 120, raw)
	if len(got) != 2 || got[1].Index != 1 {
		t.Fatalf("omitted helper behind supported call: %+v", got)
	}
	cs[1].FromLead[0].StartByte = 79
	if got = Select(q, cs, 120, raw); len(got) != 1 {
		t.Errorf("included helper for a different expression on the same line: %+v", got)
	}
	cs[1].FromLead[0].StartByte = 80 + len(cs[0].Definition.Text)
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
	child.FromLead = []Call{{Line: 21, StartByte: strings.Index(text, call)}}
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
			FromLead: []Call{{StartByte: spans[i].Start, Line: i + 1}},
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
	helper.FromLead = []Call{{Line: 7, StartByte: strings.Index(call, "quotaFor")}}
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

func TestProcessPairProtectsIndependentOperations(t *testing.T) {
	q := Interpret("How do frames get decoded and verified?", nil)
	if got := q.Residual(); got != "frames decoded verified" {
		t.Fatalf("unexpected residual %q", got)
	}
	first := body("return decode(raw)")
	first.Origin = Operation
	helper := body("return decodeAgain(raw)")
	helper.FromLead = []Call{{Line: 7, StartByte: 7, Confidence: "high"}}
	second := body("return flags != 0")
	second.Origin = Operation
	cheap := body("ok")
	cheap.Origin = Operation
	page := Select(q, []Candidate{first, helper, second, cheap}, 100, raw)
	if len(page) != 2 || page[0].Index != 0 || page[1].Index != 2 {
		t.Errorf("repeated helper or cheaper alternative displaced independent operation: %+v", page)
	}
	page = Select(q, []Candidate{first, helper, second, cheap}, len(first.Definition.Text)+len(cheap.Definition.Text), raw)
	if len(page) != 2 || page[1].Index != 3 {
		t.Errorf("cheaper option should still compete when the stronger one cannot fit: %+v", page)
	}
	second.Origin = Ranked
	if got := Select(q, []Candidate{first, second}, 100, raw); len(got) != 1 {
		t.Errorf("unrelated ranked matches were paired: %+v", got)
	}
}

func TestProcessPairPreservesCallInWindow(t *testing.T) {
	const use = "verify_ticket(request)"
	const other = "ticket.remove()"
	text := other + "\n" + strings.Repeat(" ", 160) + use
	first := body(text)
	first.Origin = Operation
	first.Definition.StartByte = 20
	start := strings.Index(text, use)
	first.Definition.Statements = []graph.StatementSpan{
		{Start: 0, End: len(other), Line: 7},
		{Start: start, End: len(text), Line: 8},
	}
	second := body("return check(request)")
	second.FromLead = []Call{{Line: 8, StartByte: 20 + start, Confidence: "high"}}
	q := Interpret("How does ticket processing work?", nil)
	if q.Residual() != "ticket processing" {
		t.Fatalf("residual %q", q.Residual())
	}
	for _, budget := range []int{len(use), 100} {
		got := Select(q, []Candidate{first, second}, budget, raw)
		if len(got) == 0 || got[0].Text != use || (len(got) == 2) != (budget == 100) {
			t.Errorf("budget %d: expected the window showing the call, got %+v", budget, got)
		}
	}
	second.FromLead[0].Line = 7
	if got := Select(q, []Candidate{first, second}, 100, raw); len(got) != 1 || got[0].Text != other {
		t.Errorf("accepted a site on the wrong line: %+v", got)
	}
}

func TestProcessPairRequiresVisibleCaller(t *testing.T) {
	const use = "verify_ticket(request)"
	const other = "ticket.remove()"
	text := other + "\n" + strings.Repeat(" ", 160) + use
	first := body("return flags != 0")
	first.Origin = Operation
	another := body(text)
	another.Definition.StartByte = 50
	start := strings.Index(text, use)
	another.Definition.Statements = []graph.StatementSpan{
		{Start: 0, End: len(other), Line: 7},
		{Start: start, End: len(text), Line: 8},
	}
	another.ToLead = []Call{{Line: 7, StartByte: 0}, {Line: 8, StartByte: 50 + start, Confidence: "high"}}
	q := Interpret("How does ticket processing work?", nil)
	selectPage := func() []Passage {
		return Select(q, []Candidate{first, another}, 100, raw)
	}
	got := selectPage()
	if len(got) != 2 || got[0].Index != 0 || got[1].Text != use {
		t.Fatalf("missing source for the caller: %+v", got)
	}
	if site, reverse, ok := another.Connection(got[0], got[1]); !ok || !reverse || site.Line != 8 {
		t.Errorf("incorrect caller or direction: %+v, reverse %t, ok %t", site, reverse, ok)
	}
	for _, site := range []Call{
		{Line: 7, StartByte: 50 + start}, {Line: 8, StartByte: 50 + start - 1}, {Line: 8, StartByte: 50 + len(text)},
	} {
		another.ToLead = []Call{site}
		if got := selectPage(); len(got) != 1 || got[0].Index != 0 {
			t.Errorf("a hidden site recruited a caller: %+v", got)
		}
	}
}

func TestProcessPairOnlySpendsOnAdditionalDocumentation(t *testing.T) {
	q := Interpret("How do lease rules limit concurrent readers?", nil)
	const text = "type LeaseRule struct{}"
	const doc = "// LeaseRule limits concurrent readers.\n"
	c := body(text)
	c.Name, c.Origin = "LeaseRule", Operation
	c.Definition.StartByte = 120
	pick := func(doc string, capacity int) Passage {
		t.Helper()
		c.Definition.Documentation = doc
		got := Select(q, []Candidate{c}, capacity, raw)
		if len(got) != 1 || got[0].Excerpt || !strings.HasSuffix(got[0].Text, text) {
			t.Fatalf("missing complete definition: %+v", got)
		}
		return got[0]
	}
	got := pick(doc, len(doc+text))
	if got.Text != doc+text || got.StartByte != 120-len(doc) || got.StartLine != 6 || got.EndLine != 7 {
		t.Errorf("missing rule or wrong offsets: %+v", got)
	}
	if pick(doc, len(doc+text)-1).Text != text || pick("// LeaseRule: limited\n", 200).Text != text ||
		pick("// A limit on concurrent readers.\n", 200).Text != text {
		t.Error("included unaffordable or unrelated comment")
	}
	c.Origin = Subject
	if pick(doc, 200).Text != text {
		t.Error("changed an exact lookup")
	}
}

func TestProcessPairCreditsActionsInCompleteDefinitions(t *testing.T) {
	q := Interpret("How do frames decode and verify?", nil)
	decode, verify := body("return raw >> 1"), body("return bits != 0")
	decode.Name, decode.Origin = "decode", Operation
	verify.Name, verify.Origin = "verify", Operation
	incidental := body("log(frames, decode, verify)")
	got := Select(q, []Candidate{decode, verify, incidental}, 200, raw)
	if len(got) != 2 || got[0].Index != 0 || got[1].Index != 1 {
		t.Errorf("a repeated mention displaced two implementations: %+v", got)
	}
}

func TestProcessPairPrefersEvidenceOfAnotherAction(t *testing.T) {
	q := Interpret("How do packets decode and verify?", nil)
	lead := body("return verify(decode(packets))")
	lead.Name, lead.Origin = "decode", Operation
	repeated, action := body("return packets.decode()"), body("return packets.verify()")
	for _, c := range []*Candidate{&repeated, &action} {
		c.Definition.Statements = []graph.StatementSpan{{Start: 0, End: len(c.Definition.Text), Line: 7}}
	}
	repeated.Name, action.Name = "decode", "verify"
	repeated.FromLead = []Call{{Line: 7, StartByte: 14}}
	action.FromLead = []Call{{Line: 7, StartByte: 7}}
	got := Select(q, []Candidate{lead, repeated, action}, 200, raw)
	if len(got) != 2 || got[1].Index != 2 {
		t.Errorf("a second decoder displaced verification: %+v", got)
	}
}

func TestCompanionRequiresAnAdditionalStep(t *testing.T) {
	q := Interpret("How does the frame queue read and write?", nil)
	read, write, helper := body("read()"), body("write()"), body("write_now()")
	read.Name, read.Origin = "read_frame", Operation
	write.Name, write.Origin = "write_frame", Operation
	helper.Name, helper.Origin = "write_frame_now", Operation
	cs := []Candidate{read, write, helper}
	one := []Passage{{Index: 0}}
	two := []Passage{{Index: 0}, {Index: 2}}
	if q.Companion(cs, one) != 1 || q.Companion(cs, two) != 1 {
		t.Error("lost stronger location for the same action")
	}
	cs[2].Name = "read_frame_now"
	if q.Companion(cs, two) != -1 {
		t.Error("added a third, unrelated suggestion")
	}
	cs = cs[:2]
	cs[1].Origin = Ranked
	if q.Companion(cs, one) != -1 {
		t.Error("added an unconnected alternative")
	}
	cs[1].FromLead = []Call{{Line: 20}}
	if q.Companion(cs, one) != 1 {
		t.Error("lost a directly connected operation")
	}
	cs[1].Name = "read"
	if q.Companion(cs, one) != -1 {
		t.Error("repeated the leader's action")
	}
	cs[1].Name = "write"
	cs[1].Definition.Text = ""
	if q.Companion(cs, one) != -1 {
		t.Error("suggested an unverified source")
	}
}

func TestProcessPreservesLeaderUnlessAnotherSourceShowsRequestedValue(t *testing.T) {
	lead := body("return enqueue(x)")
	lead.Name, lead.Origin = "submit", Operation
	other := body("return client.submit(queue, retry, delay, 429)")
	cs := []Candidate{lead, other}
	for _, tc := range []struct {
		task string
		want int
	}{
		{"How does a client submit to a queue with a retry delay?", 0},
		{"How does a client submit to a queue with a retry delay for 429?", 1},
	} {
		q := Interpret(tc.task, nil)
		got := Select(q, cs, 120, raw)
		if len(got) != 1 || got[0].Index != tc.want {
			t.Errorf("%s: got %+v", tc.task, got)
		}
	}
}

func TestProcessWhenFirstStatementExceedsCapacity(t *testing.T) {
	q := Interpret("How does the frame queue read, validate and dispatch?", nil)
	lead := body(strings.Repeat("x", 130))
	lead.Name, lead.Origin = "read_frame", Operation
	sibling := body("return isValid(f)")
	sibling.Name, sibling.Origin = "validate_frame", Operation
	callee := body("return fire(f)")
	callee.Name = "dispatch_frame"
	callee.FromLead = []Call{{Line: 7, StartByte: 21}}
	other := body("return frame.read(queue,validate,dispatch)")
	other.Name = "unrelated"
	cs := []Candidate{lead, other, sibling, callee}
	check := func(want, location int) {
		t.Helper()
		got := Select(q, cs, 80, raw)
		if len(got) != 1 || got[0].Index != want || q.Companion(cs, got) != location {
			t.Fatalf("got %+v and location %d, want index %d and location %d", got, q.Companion(cs, got), want, location)
		}
	}
	check(3, 0)
	cs[3].FromLead = nil
	check(2, 0)
	cs[0].Definition = graph.SourceDefinition{}
	check(2, -1)
	cs[2].Origin = Ranked
	check(1, -1)
}

func TestProcessPairKeepsRequestedStepAheadOfIncidentalCalls(t *testing.T) {
	q := Interpret("How do events get decoded and queued?", nil)
	lead := body("queue(decode(events)); log(events)")
	lead.Name, lead.Origin = "decode", Operation
	step, logging := body("return store.append(events)"), body("print(events)")
	step.Name, step.FromLead = "queue", []Call{{Line: 7, StartByte: 0}}
	logging.Name, logging.FromLead = "log", []Call{{Line: 7, StartByte: 23}}
	cs := []Candidate{lead, step, logging}
	got := Select(q, cs, len(lead.Definition.Text)+len(logging.Definition.Text), raw)
	if len(got) != 1 || got[0].Index != 0 || q.Companion(cs, got) != 1 {
		t.Errorf("secondary helper displaced the queued step: %+v", got)
	}
	got = Select(q, cs, 300, raw)
	if len(got) != 2 || got[1].Index != 1 {
		t.Errorf("missing queued step: %+v", got)
	}
	// The requested operation must have verified source.
	cs[1].Definition = graph.SourceDefinition{}
	got = Select(q, cs, 300, raw)
	if len(got) != 2 || got[1].Index != 2 {
		t.Errorf("unavailable source blocked the remaining evidence: %+v", got)
	}
}

func TestProcessPairCreditsSpecificCallsConfirmedByTheirBody(t *testing.T) {
	q := Interpret("How are frame checksums verified during stream reads?", nil)
	lead := body("return verifyFrameChecksum(input)")
	lead.Name, lead.Origin = "read", Operation
	step := body("return checksum == input.sum")
	step.Name, step.FromLead = "verifyFrameChecksum", []Call{{Line: 7, StartByte: 7}}
	step.Definition.Statements = []graph.StatementSpan{{Start: 0, End: len(step.Definition.Text), Line: 7}}
	other := body("return stream.read()")
	other.Name, other.Origin = "openStream", Operation
	got := Select(q, []Candidate{lead, other, step}, 200, raw)
	if len(got) != 2 || got[1].Index != 2 {
		t.Errorf("lost the implementation of the requested call: %+v", got)
	}
}

func TestInterpretDerivedActionsOnlyForProcessQuestions(t *testing.T) {
	for _, tc := range []struct {
		task     string
		resolved []string
		want     int
	}{
		{"How does verification work?", nil, 1},
		{"Where is verification defined?", nil, 0},
		{"How does verification in Frame work?", []string{"Frame"}, 0},
	} {
		m := matcher{Interpret(tc.task, tc.resolved), make(map[string]coverage)}
		if got := m.match("verify").count(); got != tc.want {
			t.Errorf("%q matched %d terms, want %d", tc.task, got, tc.want)
		}
	}
}

func TestProcessDerivedNameInLocalVariableIsNotSourceEvidence(t *testing.T) {
	q := Interpret("How are frames combined?", nil)
	const assignment = "combination = settings()"
	start := len(assignment) + 1
	lead := body(assignment + "\n" + strings.Repeat("x", 120))
	lead.Name, lead.Origin = "combineFrames", Operation
	lead.Definition.Statements = []graph.StatementSpan{
		{Start: 0, End: len(assignment), Line: 7},
		{Start: start, End: len(lead.Definition.Text), Line: 8},
	}
	if got := Select(q, []Candidate{lead}, 60, raw); len(got) > 0 {
		t.Errorf("a local variable alone justified an excerpt: %+v", got)
	}
}
