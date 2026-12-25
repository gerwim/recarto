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

func TestIndependentImplementationAddsEvidenceOnlyWithinOneTopic(t *testing.T) {
	q := Interpret("How are queued messages delivered to subscribers?", nil)
	lead := body("return queue.messages()")
	lead.Name, lead.Origin = "queuedMessages", Operation
	implementation := body("return queue.messages().deliver(subscribers)")
	implementation.Name, implementation.Origin = "queuedMessages", Alternative
	implementation.Definition.Statements = []graph.StatementSpan{{Start: 0, End: len(implementation.Definition.Text), Line: 7}}
	cost := len(lead.Definition.Text) + len(implementation.Definition.Text)
	got := Select(q, []Candidate{lead, implementation}, cost, raw)
	if len(got) != 2 || got[0].Index != 0 || got[1].Index != 1 {
		t.Fatalf("want independent implementation evidence, got %+v", got)
	}
	if _, _, ok := implementation.Connection(got[0], got[1]); ok {
		t.Fatal("inferred a call from overlapping terminology")
	}
	checkSingle := func(c Candidate, budget int) {
		t.Helper()
		if got := Select(q, []Candidate{lead, c}, budget, raw); len(got) != 1 || got[0].Index != 0 {
			t.Errorf("unexpected second source: %+v", got)
		}
	}
	checkSingle(implementation, cost-1)
	unrelated := implementation
	unrelated.Origin = Ranked
	checkSingle(unrelated, cost)
	unrelated = body("return subscribers.deliver(messages)")
	unrelated.Name, unrelated.Origin = "subscribers", Alternative
	checkSingle(unrelated, cost)
	repeats := body("return queue.messages()")
	repeats.Name, repeats.Origin = "queuedMessages", Alternative
	checkSingle(repeats, cost)
	linked := body("return subscribers")
	linked.Name = "messages"
	linked.FromLead = []Call{{Line: 7, StartByte: 13}}
	got = Select(q, []Candidate{lead, implementation, linked}, cost, raw)
	if len(got) != 2 || got[1].Index != 2 {
		t.Fatalf("an independent body displaced a visible call: %+v", got)
	}
}

func TestLeadingContractExplainsShortBody(t *testing.T) {
	q := Interpret("What prevents later handlers from running?", nil)
	const text = "ctx.i = stop"
	const doc = "// Stop prevents subsequent handlers from running.\n"
	c := body(text)
	c.Name = "Stop"
	c.Definition.StartByte = len(doc)
	c.Definition.Documentation = doc
	c.Definition.Statements = []graph.StatementSpan{{Start: 0, End: len(text), Line: 7}}
	want := func(budget int, expected string) {
		t.Helper()
		got := Select(q, []Candidate{c}, budget, raw)
		if len(got) != 1 || got[0].Text != expected || got[0].StartLine != 7-strings.Count(expected, "\n") ||
			got[0].StartByte != len(text)+len(doc)-len(expected) || got[0].Excerpt {
			t.Fatalf("got %+v, want %q", got, expected)
		}
	}
	want(len(text)+len(doc), doc+text)
	want(len(text)+len(doc)-1, text)
	c.Definition.Documentation = "// Callers may install handlers.\n"
	want(200, text)
	c.Origin = Subject
	c.Definition.Documentation = doc
	want(200, text)
}

func TestEvidenceDistinguishesNumberedProtocols(t *testing.T) {
	for _, tt := range []struct{ term, correct, other string }{
		{"IPv4", "readIPv4Header()", "readIPv6Header()"},
		{"x86", "x86_trap()", "arm86_trap()"},
		{"3D", "render3DModel()", "render2DModel()"},
		{"S3", "PushS3Object()", "PushS2Object()"},
		{"HTTP", "HTTP2Client()", "RPC2Client()"},
	} {
		q := Interpret(tt.term, nil)
		m := matcher{q, make(map[string]coverage)}
		if len(q.residual) != 1 || q.HasNumber() || m.match(tt.correct) == 0 || m.match(tt.other) != 0 {
			t.Errorf("query %q got terms %v, hits %v vs %v", tt.term, q.residual, m.match(tt.correct), m.match(tt.other))
		}
	}
}

func TestRankedImplementationBeatsContractAndWrongOwner(t *testing.T) {
	step := func(owner, name, statement string) Candidate {
		c := body(statement)
		c.Name, c.QualifiedName = name, owner+"."+name
		c.Definition.Statements = []graph.StatementSpan{{Line: 7, End: len(statement)}}
		return c
	}
	q := Interpret("When does the packet writer reject a missing field?", nil)
	lead := step("Options", "configure", "settings.enabled = true")
	lead.Definition.Documentation = "// The packet writer can reject a missing field.\n"
	lead.Definition.StartByte = len(lead.Definition.Documentation)
	reader := step("PacketReader", "check", "if missing(field) { reject(packet) }")
	writer := step("PacketWriter", "check", "if missing(field) { reject(headers) }")
	got := Select(q, []Candidate{lead, reader, writer}, 300, raw)
	if len(got) != 1 || got[0].Index != 2 || got[0].Text != writer.Definition.Text {
		t.Errorf("want the relevant implementation, got %+v", got)
	}
	got = Select(q, []Candidate{lead}, 300, raw)
	if len(got) != 1 || !strings.HasPrefix(got[0].Text, lead.Definition.Documentation) {
		t.Errorf("lost the contract without a stronger implementation: %+v", got)
	}
}

func TestRankedActionCorroboratedByCode(t *testing.T) {
	lead := body("encode(frame)")
	lead.Name = "Encode"
	other := body("read(frame, stream, header, flags)")
	other.Name = "Read"
	for _, c := range []*Candidate{&lead, &other} {
		c.Definition.Statements = []graph.StatementSpan{{Line: 7, End: len(c.Definition.Text)}}
	}
	q := Interpret("When encoding a frame, where do stream flags and the header go?", nil)
	if got := Select(q, []Candidate{lead, other}, 300, raw); len(got) != 1 || got[0].Index != 0 {
		t.Errorf("support in both the lead and its code should survive incidental terms: %+v", got)
	}
	lead.Definition.Text = "pretty(frame)"
	if got := Select(q, []Candidate{lead, other}, 300, raw); len(got) != 1 || got[0].Index != 1 {
		t.Errorf("a name alone must not receive the bonus: %+v", got)
	}
}

func TestCallEvidenceUsesOnlyVisibleAssignments(t *testing.T) {
	lead := body("observe(input)\ntotal = compute(input)")
	lead.Origin = Subject
	first := body("return limit")
	first.Origin, first.Name = Callee, "observe"
	first.FromLead = []Call{{Line: 7}}
	second := body("return accountLimit")
	second.Origin, second.Name = Callee, "compute"
	second.FromLead = []Call{{Line: 8, StartByte: strings.Index(lead.Definition.Text, "compute")}}
	q := Interpret("Which limit determines the total?", nil)
	got := Select(q, []Candidate{lead, first, second}, 200, raw)
	if len(got) != 2 || got[1].Index != 2 {
		t.Fatalf("want the helper assigned to total, got %+v", got)
	}
	second.FromLead[0].StartByte = len(lead.Definition.Text)
	got = Select(q, []Candidate{lead, first, second}, 200, raw)
	if len(got) != 2 || got[1].Index != 1 {
		t.Fatalf("an unseen call supplied evidence: %+v", got)
	}
}

func TestRepeatedHelperNeedsVisibleCallsAndBodySupport(t *testing.T) {
	lead := body("result = trim(first)\nresult = trim(second)")
	lead.Origin = Subject
	helper := body("result = shortened(input)")
	helper.Name, helper.Origin = "trim", Callee
	helper.FromLead = []Call{
		{Line: 7, StartByte: strings.Index(lead.Definition.Text, "trim")},
		{Line: 8, StartByte: strings.LastIndex(lead.Definition.Text, "trim")},
	}
	q := Interpret("What determines the final result?", nil)
	check := func(want int) {
		t.Helper()
		got := Select(q, []Candidate{lead, helper}, 200, raw)
		if len(got) != want {
			t.Errorf("got %+v, want %d passages", got, want)
		}
	}
	check(2)
	helper.Definition.Text = "log(input)"
	check(1)
	helper.Definition.Text = "result = shortened(input)"
	helper.FromLead = helper.FromLead[:1]
	check(1)
}

func TestWindowRetainsSharedNameAcrossControlsWhenItFits(t *testing.T) {
	q := Interpret("Which retry delay does this mode choose?", nil)
	const selectDelay = "switch mode {case 1: retryDelay = 4}"
	const useDelay = "for job in jobs { wait(retryDelay) }"
	makeCandidate := func(second string) Candidate {
		lines := []string{strings.Repeat("pad();", 32), selectDelay, "start()", second, "finish()"}
		c := body(strings.Join(lines, "\n"))
		at := 0
		for i, s := range lines {
			c.Definition.Statements = append(c.Definition.Statements, graph.StatementSpan{Start: at, End: at + len(s), Line: 7 + i, Control: i == 1 || i == 3})
			at += len(s) + 1
		}
		return c
	}
	together := selectDelay + "\nstart()\n" + useDelay
	for _, tc := range []struct {
		name, second string
		limit        int
		want         string
	}{
		{"same spelling", useDelay, len(together), together},
		{"tight budget", useDelay, len(together) - 1, selectDelay},
		{"different spelling", "for job in jobs { wait(oldRetryDelay) }", 128, selectDelay},
		{"one matching word", "for job in jobs { wait(delay) }", 128, selectDelay},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Select(q, []Candidate{makeCandidate(tc.second)}, tc.limit, raw)
			if len(got) != 1 || !got[0].Excerpt || got[0].Text != tc.want || got[0].StartLine != 8 {
				t.Fatalf("got %+v, want %q", got, tc.want)
			}
		})
	}
}

func TestPreviousControlKeepsDottedFieldsAndComponentNames(t *testing.T) {
	for _, tc := range []struct {
		query, first, second string
		reuse                bool
	}{
		{"request mode", "request.mode == nil", `request.mode != "text"`, true},
		{"request mode", "request.mode == nil", `response.mode != "text"`, false},
		{"request mode", "request(mode)", `request.mode != "text"`, false},
		{"mode", "request.mode == nil", `request.mode != "text"`, false},
		{"remote request", "return remote.InvalidRequest", "return remote.InvalidRequest", false},
		{"remote request", "remote.request == nil", "remote.request.isValid()", false},
		{"remote request", "remote.request == nil", "handle(remote.request)", true},
		{"retry delay", "settings.retryDelay < 1", "retryDelay == 0", true},
		{"retry delay", "retryDelay == 0", "settings.retryDelay < 1", true},
	} {
		last := map[string]int{}
		m := matcher{Interpret(tc.query, nil), make(map[string]coverage)}
		first := m.previousControl(last, 1, tc.first)
		second := m.previousControl(last, 2, tc.second)
		if first != 0 || (second == 1) != tc.reuse {
			t.Errorf("%s then %s for %s: %d,%d", tc.first, tc.second, tc.query, first, second)
		}
	}
}

func TestSelectShowsCompetingDispatchEntries(t *testing.T) {
	const prefix = "configure_request_handler_route(message, header, retry, primary)"
	dispatch := []string{"on(request, SEND, send)", "on(request, SEND, retry)", "on(request, RETRY, retry)"}
	all := append([]string{prefix}, dispatch...)
	all = append(all, "on(request, STOP, stop)", "finish()")
	c := body(strings.Join(all, "\n"))
	c.Origin = Operation
	c.Name = "dispatch"
	pos := 0
	for i, stmt := range all {
		c.Definition.Statements = append(c.Definition.Statements, graph.StatementSpan{Start: pos, End: pos + len(stmt), Line: 7 + i})
		pos += len(stmt) + 1
	}
	want := strings.Join(dispatch, "\n")
	for _, task := range []string{"How does the message handler fall back from SEND to RETRY?", "Why can a header reach my request handler with only a RETRY route?"} {
		q := Interpret(task, nil)
		got := Select(q, []Candidate{c}, len(want)+8, raw)
		if len(got) != 1 || got[0].Text != want || got[0].StartLine != 8 || got[0].EndLine != 10 {
			t.Errorf("%s: expected both destinations and the shared handler, got %+v", task, got)
		}
		got = Select(q, []Candidate{c}, len(want)+8, func(p Passage) int { return len(p.Text) + 9 })
		if len(got) != 1 || got[0].Text == want || len(got[0].Text)+9 > len(want)+8 {
			t.Errorf("did not preserve the affordable excerpt: %+v", got)
		}

	}
}

func TestDispatchRequiresOneUnambiguousGroup(t *testing.T) {
	const primary = "hooks.route(READ, cache.read);"
	const fallback = "hooks.route(READ, disk.read);"
	fixture := func(lines ...string) alternatives {
		c := body(strings.Join(lines, "\n"))
		c.Definition.StartByte = 47
		for i, offset := 0, 0; i < len(lines); i++ {
			end := offset + len(lines[i])
			if lines[i] != "" {
				c.Definition.Statements = append(c.Definition.Statements, graph.StatementSpan{Start: offset, End: end, Line: 7 + i})
			}
			offset = end + 1
		}
		return alternatives{source: c}
	}
	q := Interpret("What happens when the cache handles READ?", nil)
	g := fixture(primary, fallback)
	want := g.source.Definition.Text
	p, ok := q.dispatch(g, len(want))
	if !ok || p.Text != want || p.StartByte != 47 || p.StartLine != 7 || p.EndLine != 8 {
		t.Fatalf("dispatch %+v %v", p, ok)
	}
	if _, ok := q.dispatch(g, len(want)-1); ok {
		t.Fatal("returned part of an oversized dispatch")
	}
	for _, tc := range []alternatives{
		fixture(primary, "other(READ, disk.read);"),
		fixture(primary, "hooks.route(SAVE, disk.read);"),
		fixture(primary, "hooks.route(SAVE, cache.read);"),
		fixture(primary, "hooks.route(READ, disk.read());"),
		fixture(primary, primary), fixture(primary, "", fallback),
		fixture(primary, fallback, "done()", primary, fallback),
		fixture("on(SAVE, store)", "on(SAVE, sync)"),
	} {
		if p, ok := q.dispatch(tc, 1024); ok {
			t.Errorf("accepted unrelated group %+v", p)
		}
	}
	for _, task := range []string{"What handles read?", "What handles READ and SAVE?", "Which READ returns code 409?"} {
		if _, ok := Interpret(task, nil).dispatch(g, 1024); ok {
			t.Errorf("accepted %q", task)
		}
	}
	g.options = []option{{complete: true}}
	if _, ok := q.dispatch(g, 1024); ok {
		t.Fatal("replaced a complete definition")
	}
	g.options = nil
	g.source.Origin = Subject
	if _, ok := q.dispatch(g, 1024); ok {
		t.Fatal("overrode a named subject")
	}
}

func TestSelectShowsTheStatedCondition(t *testing.T) {
	const other = "if busy { worker.wait(device.in_use) }"
	const diagnostic = "for !ready { worker.wait(f'{device} is in use, trying another one') }"
	c := body(other + "\n" + diagnostic)
	c.Origin = Operation
	c.Name = "check"
	c.Definition.Statements = []graph.StatementSpan{
		{End: len(other), Line: 7, Control: true},
		{Start: len(other) + 1, End: len(c.Definition.Text), Line: 8, Control: true},
	}
	task := "How does the worker wait when a device is in use?"
	for _, tc := range []struct {
		question string
		limit    int
		want     string
	}{
		{task, len(diagnostic), diagnostic},
		{task, len(diagnostic) - 1, other},
		{task, len(c.Definition.Text), c.Definition.Text},
		{"How does a worker wait for device use?", len(diagnostic), other},
	} {
		got := Select(Interpret(tc.question, nil), []Candidate{c}, tc.limit, func(p Passage) int { return len(p.Text) })
		if len(got) != 1 || got[0].Text != tc.want {
			t.Errorf("%s at %d: %+v, want %q", tc.question, tc.limit, got, tc.want)
		}
	}
}

func TestProcessPairPrefersConfirmedCallOverUnlinkedAction(t *testing.T) {
	q := Interpret("How do packets decode and verify?", nil)
	lead := body("return verify(packets)")
	lead.Name, lead.Origin = "decode", Operation
	linked, other := body("return packets.verify()"), body("return valid")
	linked.Name, other.Name, other.Origin = "verify", "verify", Operation
	linked.FromLead = []Call{{Line: 7, StartByte: 7}}
	linked.Definition.Statements = []graph.StatementSpan{{Start: 0, End: len(linked.Definition.Text), Line: 7}}
	check := func(want int) {
		t.Helper()
		got := Select(q, []Candidate{lead, other, linked}, 200, raw)
		if len(got) != 2 || got[0].Index != 0 || got[1].Index != want {
			t.Fatalf("want supporting passage %d, got %+v", want, got)
		}
	}
	check(2)
	linked.FromLead[0].StartByte = len(lead.Definition.Text)
	check(1)
}

func TestProcessPairSkipsUnlinkedRepetition(t *testing.T) {
	q := Interpret("How do packets decode and verify?", nil)
	lead, other := body("decode(packets)"), body("return decode(packets)")
	lead.Name, lead.Origin = "decode", Operation
	other.Name, other.Origin = "decode", Operation
	selectPair := func() []Passage {
		return Select(q, []Candidate{lead, other}, 200, raw)
	}
	if got := selectPair(); len(got) != 1 || got[0].Index != 0 {
		t.Fatalf("repeated the same topic in an unconnected implementation: %+v", got)
	}
	other.ToLead = []Call{{Line: 7, StartByte: 7}}
	if got := selectPair(); len(got) != 2 {
		t.Fatalf("lost a verified call: %+v", got)
	}
	other.ToLead = nil
	other.Definition.Text = "return verify(decode(packets))"
	if got := selectPair(); len(got) != 2 {
		t.Fatalf("lost an additional action: %+v", got)
	}
}

func TestSelectCanReplaceSingleWordFragmentWithStrongerImplementation(t *testing.T) {
	q := Interpret("How does the server free space under a memory limit?", nil)
	const log = "log(server)"
	lead := body(log + "\n" + strings.Repeat("padding ", 30))
	lead.Name, lead.Origin = "allocate", Operation
	lead.Definition.Statements = []graph.StatementSpan{
		{Line: 7, Start: 0, End: len(log)},
		{Line: 8, Start: len(log) + 1, End: len(lead.Definition.Text)},
	}
	other := body("return free(server, memory, limit)")
	other.Origin = Alternative
	check := func(want int) {
		t.Helper()
		got := Select(q, []Candidate{lead, other}, 80, raw)
		if len(got) != 1 || got[0].Index != want {
			t.Fatalf("want primary %d, got %+v", want, got)
		}
	}
	check(1)
	other.Origin = Ranked
	check(0) // The runner-up needs independent support from search.
	other.Origin = Alternative
	lead.Name = "free"
	check(0)
	lead.Name = "allocate"
	lead.Definition.Text = log
	lead.Definition.Statements = lead.Definition.Statements[:1]
	check(0) // A complete leading action still takes priority.
}

func TestSelectFinalizerRequiresVisibleCallAndImplementation(t *testing.T) {
	const cleanup = "finally { release(quota); }"
	pre := "try { acquire();\n" + strings.Repeat(" ", 200) + "} "
	lead := body(pre + cleanup)
	lead.Origin = Subject
	lead.Definition.Statements = []graph.StatementSpan{{
		Line: 7, Start: 0, End: len(pre + cleanup), FinallyStart: len(pre),
	}}
	helper := body("return quota - 1")
	helper.Name, helper.Origin = "release", Callee
	q := Interpret("How much quota does release return?", nil)
	pick := func(budget int) []Passage {
		return Select(q, []Candidate{lead, helper}, budget, raw)
	}
	helper.FromLead = []Call{{Line: 7, StartByte: 6}}
	if got := pick(100); len(got) != 0 {
		t.Errorf("call outside the clause: %+v", got)
	}
	helper.FromLead[0] = Call{Line: 8, StartByte: len(pre) + 10}
	if got := pick(100); len(got) != 2 || got[0].Text != cleanup || got[0].StartLine != 8 || got[1].Index != 1 {
		t.Errorf("missing complete finalizer or callee: %+v", got)
	}
	if got := pick(len(cleanup)); len(got) > 0 {
		t.Errorf("standalone cleanup excerpt: %+v", got)
	}
}

func TestSelectNestedBlocksOnlyWhenOuterStatementExceedsCapacity(t *testing.T) {
	const innerGuard = "if quota > limit { return denyError }"
	const unguardedExit = "return fallbackQuota"
	pad := strings.Repeat("// padding line\n", 40)
	outerLoop := "for _, item := range items {\n" + pad + innerGuard + "\n}\n"
	c := body(outerLoop)
	c.Origin = Operation
	innerStart := strings.Index(outerLoop, innerGuard)
	c.Definition.Statements = []graph.StatementSpan{{
		Start: 0, End: len(outerLoop) - 1, Line: 7, Control: true,
		Blocks: []graph.StatementGroup{{
			Spans: []graph.StatementSpan{{
				Start: innerStart, End: innerStart + len(innerGuard),
				Line: 7 + strings.Count(outerLoop[:innerStart], "\n"), Control: true,
			}},
		}},
	}}
	q := Interpret("When does quota exceed the limit and return a deny error?", nil)
	// When the outer loop cannot fit, the self-contained inner guard is selected.
	got := Select(q, []Candidate{c}, len(innerGuard)+16, raw)
	if len(got) != 1 || got[0].Text != innerGuard {
		t.Fatalf("expected inner guard when outer loop exceeds budget, got %+v", got)
	}
	// When the complete outer loop fits, keep the outer loop rather than shrinking it.
	other := body("log(limit)")
	other.Origin = Operation
	got = Select(q, []Candidate{c, other}, len(outerLoop)+len(other.Definition.Text)-5, raw)
	if len(got) != 1 || got[0].Text != outerLoop[:len(outerLoop)-1] {
		t.Fatalf("expected fitting outer loop to stay intact, got %+v", got)
	}
	// Inside a conditional branch, never lift a bare exit without an inner control.
	outerIf := "if accountDisabled {\n" + pad + unguardedExit + "\n}\n"
	exitStart := strings.Index(outerIf, unguardedExit)
	cond := body(outerIf)
	cond.Origin = Operation
	cond.Definition.Statements = []graph.StatementSpan{{
		Start: 0, End: len(outerIf) - 1, Line: 7, Control: true,
		Blocks: []graph.StatementGroup{{
			Conditional: true,
			Spans: []graph.StatementSpan{{
				Start: exitStart, End: exitStart + len(unguardedExit),
				Line: 7 + strings.Count(outerIf[:exitStart], "\n"),
			}},
		}},
	}}
	qExit := Interpret("When is fallback quota returned?", nil)
	if got := Select(qExit, []Candidate{cond}, len(unguardedExit)+32, raw); len(got) != 0 {
		t.Fatalf("lifted bare return out of enclosing condition: %+v", got)
	}
}

func TestHyphenatedStandardsDoNotCreateNumericConstraints(t *testing.T) {
	q := Interpret("When serializing XML to UTF-16 or UTF-32, where does UTF-8 string writing rewind?", nil)
	if q.HasNumber() {
		t.Fatalf("hyphenated encoding created numeric constraint: %v (numbers=%b)", q.residual, q.numbers)
	}
}

func TestSelectPrefersLibraryOverSecondarySnippetAndRefinedName(t *testing.T) {
	q := Interpret("Where does the jittered exponential backoff formula short-circuit on overflow?", nil)
	lib := body("if math.IsInf(power) { return maxDelay }")
	lib.Name, lib.Path = "DecorrelatedJitterBackoff", "src/Core/RetryHelper.cs"
	snippet := body("// retry policy exponential backoff jitter formula short circuit overflow\nuseJitter()")
	snippet.Name, snippet.Path = "PatternSleeping", "src/Snippets/Docs/Retry.cs"
	got := Select(q, []Candidate{lib, snippet}, 200, raw)
	if len(got) != 1 || got[0].Index != 0 {
		t.Fatalf("secondary snippet displaced library primary: %+v", got)
	}

	// An oversized lead matching only the generic verb lets a complete sibling
	// whose name strictly refines the lead compete.
	q4 := Interpret("How does IPv4 host parsing enforce upper bounds on segments?", nil)
	lead6 := body("let segments = parse();\n" + strings.Repeat("// ipv6 work\n", 30))
	lead6.Name, lead6.Origin = "parse_ipv6addr", Operation
	lead6.Definition.Statements = []graph.StatementSpan{
		{Start: 0, End: 23, Line: 7},
		{Start: 24, End: len(lead6.Definition.Text), Line: 8},
	}
	v4 := body("if segments > 4 || upper > 255 { return ErrBounds }")
	v4.Name, v4.Origin = "parse_ipv4addr", Alternative
	v4.Definition.Statements = []graph.StatementSpan{{Start: 0, End: len(v4.Definition.Text), Line: 7}}
	got4 := Select(q4, []Candidate{lead6, v4}, 120, raw)
	if len(got4) != 1 || got4[0].Index != 1 || got4[0].Text != v4.Definition.Text {
		t.Fatalf("expected complete refined operation, got %+v", got4)
	}
}

func TestCompleteBodyIncludesInterStatementCommentEvidence(t *testing.T) {
	q := Interpret("When does an HTTP 301 redirect rewrite POST to GET?", nil)
	first := "if code == FOUND {\n  method = GET\n}"
	comment := "# If POST gets 301, rewrite to GET.\n"
	second := "if code == MOVED && method == POST {\n  method = GET\n}"
	full := first + "\n" + comment + second
	lead := body(full)
	lead.Name = "redirect_method"
	lead.Definition.Statements = []graph.StatementSpan{
		{Start: 0, End: len(first), Line: 7, Control: true},
		{Start: len(first) + 1 + len(comment), End: len(full), Line: 11, Control: true},
	}
	other := body("return code in (\n  # 301 redirect may change to GET\n  MOVED,\n)")
	other.Name = "has_redirect"
	other.Definition.Statements = []graph.StatementSpan{{Start: 0, End: len(other.Definition.Text), Line: 7}}
	got := Select(q, []Candidate{lead, other}, 300, raw)
	if len(got) != 1 || got[0].Index != 0 {
		t.Fatalf("inter-statement comment in complete body was ignored: %+v", got)
	}
}
