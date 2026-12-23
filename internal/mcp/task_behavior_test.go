package mcp

import (
	"slices"
	"strings"
	"testing"
)

const frameQuestion = "How does frame decoding and verification work?"

func TestTaskExplainsOperationsWithinBudget(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"frames.rs": `fn decode_frame(raw: u8) -> u8 { raw >> 1 }
fn verify_frame(frame: u8) -> bool { frame > 0 }
pub fn ingest_frame(raw: u8) -> bool { verify_frame(decode_frame(raw)) }`,
		"transport.ts": `export function frameDecodingAndVerification(raw: number) { return client.send(raw) }`,
	})
	for _, budget := range []int{32, 68, 124, 165, 240, 550} {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: frameQuestion, IncludeSnippet: true, TokenBudget: budget})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, budget)
		shown := func(name string) bool {
			return slices.ContainsFunc(out.Symbols, func(s TaskSymbol) bool { return s.Symbol == name && s.Path == "frames.rs" })
		}
		if budget == 550 && (len(out.Symbols) < 3 || out.Symbols[0].Symbol != "ingest_frame" || out.Symbols[0].Snippet == "" || len(out.Calls) != 2) {
			t.Errorf("incomplete explanation: %+v", out)
		}
		for _, c := range out.Calls {
			if !shown(c.Caller) || !shown(c.Callee) || c.Path != "frames.rs" || c.Line != 3 || c.Caller != "ingest_frame" || c.Confidence == "low" {
				t.Errorf("budget %d: invalid or dangling link: %+v", budget, out)
			}
		}
	}
}

func TestTaskExplainsBothTestedOperations(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"frames.go": `package codec
func DecodeFrame(n int) int { return n >> 1 }
func VerifyFrame(n int) bool { return n != 0 }`,
		"frames_test.go": `package codec
func TestSetup() { DecodeFrame(0) }
func TestDecodeSmall() { DecodeFrame(1) }
func TestDecodeHuge() { DecodeFrame(2) }
func TestDecodeBad() { DecodeFrame(3) }
func TestDecodeEmpty() { DecodeFrame(0) }
func TestDecodeFrameTruncated() { DecodeFrame(10) }
func TestVerify() { VerifyFrame(1) }`,
	})
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: frameQuestion})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Tests) != taskTestLimit || out.Tests[0].For == out.Tests[1].For || len(out.Calls) != 0 {
		t.Errorf("expected tests of both independent operations: %+v", out)
	}
	if !slices.ContainsFunc(out.Tests, func(test TaskTest) bool { return test.Symbol == "TestDecodeFrameTruncated" }) {
		t.Errorf("a better match was crowded out by setup: %+v", out.Tests)
	}
	without, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: frameQuestion + " Exclude tests."})
	if err != nil || len(without.Tests) > 0 {
		t.Errorf("test scope lost: %+v, %v", without, err)
	}
}

func TestTaskPassageExplainsTwoIndependentMethods(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"queue.rs": `pub struct FrameQueue;
impl FrameQueue {
    pub fn decode_frame(&self, n: u8) -> u8 { n >> 1 }
    pub fn verify_frame(&self, n: u8) -> bool { n != 0 }
}`,
		"api.py": `def frame_decoding_and_verification(x):
    return client.post(x)`,
	})
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How does the frame queue decode and verify frames?", Evidence: "passages_v1"})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, got, got.BudgetUsed, 550)
	if len(got.Symbols) != 2 || len(got.Calls) != 0 {
		t.Fatalf("expected two independent definitions: %+v", got)
	}
	for _, r := range got.Symbols {
		if r.Path != "queue.rs" || r.Relation != "" || !strings.Contains(r.Snippet, "pub fn") {
			t.Errorf("invalid evidence: %+v", r)
		}
	}
}

func TestTaskPassageBudgetKeepsComplementaryLocation(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"frames.py": "def decode_frame(data):\n    return data[1:]\n" +
			"def verify_frame(data):\n    return data == '" + strings.Repeat("example ", 120) + "'\n",
	})
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How do frames decode and verify?", Evidence: "passages_v1", TokenBudget: 136})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, out, out.BudgetUsed, 136)
	if len(out.Symbols) != 2 || !out.Truncated || out.Symbols[0].Snippet == "" || out.Symbols[1].Snippet != "" || out.Symbols[1].Excerpt != "" || len(out.Calls) != 0 {
		t.Errorf("expected a supporting location without a fabricated connection: %+v", out)
	}
}

func TestTaskPassageShowsCallerOfLeadingOperation(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"tickets.py": `def verify_ticket(ticket):
    return ticket.valid

def accept_ticket(ticket):
    return verify_ticket(ticket)
`,
	})
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How do tickets get verified?", Evidence: "passages_v1"})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, got, got.BudgetUsed, 550)
	if len(got.Symbols) != 2 || got.Symbols[0].Symbol != "verify_ticket" || len(got.Calls) != 1 {
		t.Fatalf("missing a supporting caller: %+v", got)
	}
	link := got.Calls[0]
	if link.Caller != got.Symbols[1].Symbol || link.Callee != "verify_ticket" || link.Line != 5 || link.Path != "tickets.py" ||
		!strings.Contains(got.Symbols[1].Snippet, "return verify_ticket(ticket)") {
		t.Errorf("incorrect direction or source: %+v", got)
	}
}

func TestTaskPassageShowsRuleOnType(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	const doc = "/// QueuePolicy limits concurrent readers before processing jobs.\n"
	const declaration = "pub struct QueuePolicy { pub maximum: usize }"
	a := passageApp(t, map[string]string{
		"policy.rs": "fn earlier() {}\n\n" + doc + declaration + "\n",
	})
	out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: "How do queue policies limit concurrent readers?", Evidence: "passages_v1"})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, out, out.BudgetUsed, 550)
	if len(out.Symbols) != 1 || out.Symbols[0].StartLine != 3 || out.Symbols[0].Line != 4 || out.Symbols[0].Snippet != doc+declaration {
		t.Fatalf("missing rule or invalid source range: %+v", out)
	}
}

func TestCompactExplanationPreservesSeparateOperations(t *testing.T) {
	a := TaskCall{Caller: "Read", Callee: "Decode"}
	b := TaskCall{Caller: "Read", Callee: "Check"}
	c := TaskCall{Caller: "Write", Callee: "Encode"}
	for _, tc := range []struct {
		calls []TaskCall
		want  TaskCall
	}{
		{[]TaskCall{a, b}, b},
		{[]TaskCall{a, b, c}, c},
		{[]TaskCall{a, b, {Caller: "Read", Callee: "Parse"}}, b},
	} {
		got := taskEvidence{calls: tc.calls}
		got.compactCalls()
		if got.more != (len(tc.calls) > 2) || !slices.Equal(got.calls, []TaskCall{a, tc.want}) {
			t.Errorf("unexpected links %+v", got)
		}
	}
}

func TestOversizedLeaderKeepsLocationWithoutCallClaim(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"frames.py": "def decode_frame(data):\n    return verify_frame(data) and data == '" + strings.Repeat("example ", 120) + "'\n\n" +
			"def verify_frame(data):\n    return data[0] == 1\n",
	})
	const task = "How do frames decode and verify?"
	page, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, IncludeSnippet: true})
	if err != nil || len(page.Symbols) == 0 || page.Symbols[0].Symbol != "decode_frame" {
		t.Fatalf("expected decode_frame as leader: %+v, %v", page, err)
	}
	for _, budget := range []int{136, 180, 220} {
		out, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: task, Evidence: "passages_v1", TokenBudget: budget})
		if err != nil {
			t.Fatal(err)
		}
		checkBudget(t, out, out.BudgetUsed, budget)
		if len(out.Symbols) != 2 || !out.Truncated || len(out.Calls) != 0 || out.Symbols[0].Symbol != "verify_frame" || out.Symbols[0].Snippet == "" ||
			out.Symbols[1].Symbol != "decode_frame" || out.Symbols[1].Snippet != "" || out.Symbols[1].Excerpt != "" {
			t.Errorf("budget %d: unexpected response %+v", budget, out)
		}
	}
}

func TestTaskExplainsWithRequestedSourceBeforeOptionalCalls(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"frames.py": `def decode_frame(data):
    return data[1:]

def verify_frame(data):
    return data[0] == 1

def ingest_frame(raw):
    if len(raw) < 2:
        return False
    frame = decode_frame(raw)
    if not frame:
        return False
    return verify_frame(frame)
`,
	})
	in := TaskContextInput{Task: frameQuestion, IncludeSnippet: true}
	full, err := GetTaskContext(t.Context(), a, in)
	if err != nil || len(full.Calls) == 0 || len(full.Symbols) < 3 || full.Symbols[0].Snippet == "" {
		t.Fatalf("expected a snippet and calls: %+v, %v", full, err)
	}
	full.Calls = nil
	full.Truncated = false // reserve the wider JSON flag
	in.TokenBudget = measureBudget(&full, &full.BudgetUsed)
	got, err := GetTaskContext(t.Context(), a, in)
	if err != nil || !got.Truncated || len(got.Calls) > 0 || !slices.Equal(full.Symbols, got.Symbols) {
		t.Fatalf("requested source lost to an optional link: %+v, %v", got, err)
	}
	checkBudget(t, got, got.BudgetUsed, in.TokenBudget)

	// A verified body fits with the first two locations, but would
	// displace the third directly connected operation.
	full.Symbols = full.Symbols[:2]
	in.TokenBudget = measureBudget(&full, &full.BudgetUsed)
	linked, err := GetTaskContext(t.Context(), a, in)
	if err != nil || !linked.Truncated || len(linked.Symbols) != 3 || linked.Symbols[0].Snippet != "" {
		t.Fatalf("lost a requested operation: %+v, %v", linked, err)
	}
	checkBudget(t, linked, linked.BudgetUsed, in.TokenBudget)
}

func TestTaskPassageCitesTheVisibleRepeatedCall(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	source := "def verify_frame(data):\n    return data.valid\n\n" +
		"def decode_frame(data):\n    return data + '" + strings.Repeat("padding ", 180) + "'\n\n" +
		"def ingest_frame(raw):\n    valid = verify_frame(raw)\n    # " + strings.Repeat("padding ", 180) +
		"\n    return verify_frame(decode_frame(raw))\n"
	a := passageApp(t, map[string]string{"frames.py": source})
	got, err := GetTaskContext(t.Context(), a, TaskContextInput{Task: frameQuestion, Evidence: "passages_v1", TokenBudget: 320})
	if err != nil {
		t.Fatal(err)
	}
	checkBudget(t, got, got.BudgetUsed, 320)
	if len(got.Calls) != 1 || got.Calls[0].Caller != "ingest_frame" || got.Calls[0].Callee != "verify_frame" ||
		got.Calls[0].Line != 10 || got.Symbols[0].Excerpt != "return verify_frame(decode_frame(raw))" {
		t.Errorf("missing the second site or cited the hidden first site: %+v", got)
	}
}

func TestTaskExplainsWithSnippetBeforeMoreAlternatives(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	a := passageApp(t, map[string]string{
		"frames.py": `def decode_frame(data):
    value = data[1:]
    if not value:
        raise ValueError("Empty frame")
    return value

def verify_frame(data):
    return data[0] == 1

def decode_frame_copy(data):
    return data[2:]

def decode_frame_header(data):
    return data[:2]
`,
	})
	in := TaskContextInput{Task: frameQuestion, IncludeSnippet: true}
	full, err := GetTaskContext(t.Context(), a, in)
	if err != nil || len(full.Symbols) < 3 || len(full.Calls) > 0 || full.Symbols[0].Snippet == "" {
		t.Fatalf("expected a snippet and separate alternatives: %+v, %v", full, err)
	}
	pair := TaskContextOutput{Symbols: full.Symbols[:2]}
	in.TokenBudget = measureBudget(&pair, &pair.BudgetUsed)
	compact, err := GetTaskContext(t.Context(), a, in)
	if err != nil || !compact.Truncated || !slices.Equal(compact.Symbols, pair.Symbols) {
		t.Fatalf("lost leading pair or source: %+v, %v", compact, err)
	}
	checkBudget(t, compact, compact.BudgetUsed, in.TokenBudget)

	// If even the second location would be lost, keep a map instead.
	pair.Truncated = true
	in.TokenBudget = measureBudget(&pair, &pair.BudgetUsed) - 1
	tiny, err := GetTaskContext(t.Context(), a, in)
	if err != nil || !tiny.Truncated || len(tiny.Symbols) < 2 || tiny.Symbols[0].Snippet != "" || tiny.Symbols[1] != pair.Symbols[1] {
		t.Fatalf("lost second location: %+v, %v", tiny, err)
	}
	checkBudget(t, tiny, tiny.BudgetUsed, in.TokenBudget)
}
