package mcp

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestNoteExcerpt(t *testing.T) {
	const problem = "Gateway refuses uploads. "
	const cause = "Root cause: one worker reads the pending file."
	const fix = "Fix: rename files atomically."
	padding := strings.Repeat("More detail about the operating system. ", 6)
	report := problem + padding + cause + "\n" + fix
	for _, tc := range []struct{ task, body, want string }{
		{"Gateway refuses uploads", report, cause + "\n" + fix},
		{"Why does the gateway refuse uploads?", report, cause + "\n" + fix},
		{"How do I fix gateway uploads?", report, fix},
		{"Gateway refuses uploads", problem + padding + "\n\n**Solution:** retry after 250 ms.", "**Solution:** retry after 250 ms."},
		{"Gateway uploads", problem + padding + "\r\n## Workaround\r\nDo not change the setting.", "## Workaround\r\nDo not change the setting."},
		{"Gateway uploads", problem + padding + "— fix (old clients): change the buffer.", "fix (old clients): change the buffer."},
		{"Gateway uploads", problem + padding + "Fixed by polling the queue once.", "Fixed by polling the queue once."},
	} {
		r := planTask(TaskContextInput{Task: tc.task}, true)
		if got := r.noteExcerpt(tc.body); got != excerptMarker+tc.want {
			t.Errorf("%s: got %q, want %q", tc.task, got, tc.want)
		}
	}
}

func TestNoteExcerptKeepsMatchingClause(t *testing.T) {
	const problem = "Gateway refuses uploads."
	const fix = "Fix: rotate the token."
	const task = "Gateway refuses uploads"
	for _, tc := range []struct{ task, body string }{
		{task, problem + "\n\nA different issue. " + fix},
		{task, problem + "\n\nAnother incident.\n" + fix},
		{task, problem + "\n- A different error. " + fix},
		{task, problem + "\n2. A different error. " + fix},
		{task, problem + "\n# Another incident\n" + fix},
		{task, problem + " Issue: bad credentials. " + fix},
		{task, problem + "\n```\n" + fix + "\n```"},
		{task, problem + " Never apply this fix: change all permissions."},
		{task, problem + strings.Repeat(" Dependency failed.", 30) + " " + fix},
		{"Find \"Gateway refuses uploads\"", problem + " " + fix},
		{"Why does the gateway refuse uploads?", problem + " " + fix},
		{"Fix the gateway", problem + " Root cause: expired token."},
		{"", problem + " " + fix},
		{"Read receipts", problem + " " + fix},
	} {
		body := tc.body + strings.Repeat(" More detail.", 30)
		r := planTask(TaskContextInput{Task: tc.task}, true)
		if got, want := r.noteExcerpt(body), taskExcerpt(body, tc.task); got != want {
			t.Errorf("%s: got %q, want %q", tc.task, got, want)
		}
	}
}

func TestNoteExcerptUTF8(t *testing.T) {
	body := "Résumés were missing. Decision: " + strings.Repeat("黒🌕 ", 100)
	r := planTask(TaskContextInput{Task: "Missing resumes"}, true)
	got := r.noteExcerpt(body)
	if !strings.HasPrefix(got, excerptMarker+"Decision: ") || !utf8.ValidString(got) || len(got) > previewBytes+len("…") {
		t.Fatal(got)
	}
}

func TestNoteExcerptChange(t *testing.T) {
	const symptom = "Checkout dropped pending reservations. "
	padding := strings.Repeat("Only some accounts were affected. ", 5)
	const cause = "Cause: the cache was reset. "
	const remedy = "Fix: store reservations in the database."
	for _, tc := range []struct{ task, body, want string }{
		{"Checkout dropped reservations", "Added a durable reservation log.", "Added a durable reservation log."},
		{"Checkout dropped reservations", "Now orders expire at midnight.", "Now orders expire at midnight."},
		{"Checkout dropped reservations", "Short answer: retry the reservation.", "Short answer: retry the reservation."},
		{"Checkout dropped reservations", "Final verdict: never retry.", "Final verdict: never retry."},
		{"Checkout dropped reservations", cause + strings.Repeat("The cache emptied. ", 10) + remedy, remedy},
		{"Why did checkout drop reservations?", cause + strings.Repeat("The cache emptied. ", 10) + remedy, cause},
		{"Fix checkout reservations", "Added more logging. " + remedy, remedy},
		{"Checkout dropped reservations", "Now we have more data. " + remedy, remedy},
	} {
		r := planTask(TaskContextInput{Task: tc.task}, true)
		if got := r.noteExcerpt(symptom + padding + tc.body); !strings.HasPrefix(got, excerptMarker+tc.want) {
			t.Errorf("%s: got %q, want prefix %q", tc.task, got, tc.want)
		}
	}
}

func TestNoteExcerptListHeading(t *testing.T) {
	padding := strings.Repeat("Background on scheduling. ", 12)
	for _, tc := range []struct{ heading, want string }{
		{"Never schedule these jobs:\n- ", "Never schedule these jobs:\n- "},
		{"Never schedule these jobs:\r\n  * ", "Never schedule these jobs:\r\n  * "},
		{"Earlier work:\n\n- ", "- "},
		{"Earlier work:\n- different job\n- ", "- "},
		{"Never " + strings.Repeat("schedule ", 28) + "these jobs:\n- ", "- "},
	} {
		body := padding + tc.heading + "refresh account balance. " + padding
		got := planTask(TaskContextInput{Task: "Refresh account balance"}, true).noteExcerpt(body)
		if !strings.HasPrefix(got, excerptMarker+tc.want+"refresh account balance") {
			t.Errorf("heading %q: got %q", tc.heading, got)
		}
	}
}

func TestNoteExcerptPluralsAbbreviationsAndTestFooters(t *testing.T) {
	padding := strings.Repeat("General background on system behavior. ", 8)

	// Plural & abbreviation matching: "configuration and documentation" matches "config and docs".
	bodyAbbrev := padding + "The loader now reads config and docs from the workspace root. " + padding +
		"Tests: TestSearchConfigAndDocumentationLoader."
	got := planTask(TaskContextInput{Task: "loader ignores configuration and documentation"}, true).noteExcerpt(bodyAbbrev)
	if !strings.Contains(got, "reads config and docs") || strings.Contains(got, "TestSearchConfig") {
		t.Fatalf("expected prose config/docs match ahead of Test* footer, got %q", got)
	}

	// Asking explicitly about tests keeps Test* identifier priority.
	gotTest := planTask(TaskContextInput{Task: "test for configuration and documentation loader"}, true).noteExcerpt(bodyAbbrev)
	if !strings.Contains(gotTest, "TestSearchConfigAndDocumentationLoader") {
		t.Fatalf("expected explicit test query to surface Test* identifier, got %q", gotTest)
	}

	// Prose "Root cause found..." label without colon after symptom match.
	bodyCause := "Indexing call sites is slow on large repositories. " + padding +
		"\n\nRoot cause found during profiling: receiver bindings were recomputed twice."
	gotCause := planTask(TaskContextInput{Task: "indexing call sites is slow"}, true).noteExcerpt(bodyCause)
	if !strings.HasPrefix(gotCause, excerptMarker+"Root cause found during profiling:") {
		t.Fatalf("expected Root cause found transition, got %q", gotCause)
	}

	// Oversized label preambles (> width/2 before ": ") trim to the actual diagnosis.
	longHarness := "Root cause found by profiling each sub-step on the real store (" +
		strings.Repeat("harness_detail_", 6) + "): strategies recomputed an identical prefix."
	gotTrim := planTask(TaskContextInput{Task: "indexing call sites is slow"}, true).noteExcerpt(
		"Indexing call sites is slow on large repositories. " + padding + "\n\n" + longHarness)
	if !strings.Contains(gotTrim, "strategies recomputed an identical prefix") {
		t.Fatalf("expected oversized label preamble to preserve diagnosis, got %q", gotTrim)
	}

	// Paragraph leading CHANGE:/Decision: precedes a trailing Rationale: restating the symptom.
	bodyDecision := "Decision resolving feedback.\n\nCHANGE: explicit kind filters now apply to pinned items too. " +
		strings.Repeat("Implementation detail. ", 8) +
		"Rationale: asking for only learnings still returned guardrails."
	gotDecision := planTask(TaskContextInput{Task: "asking for only learnings still returns guardrails"}, true).noteExcerpt(bodyDecision)
	if !strings.HasPrefix(gotDecision, excerptMarker+"CHANGE: explicit kind filters") {
		t.Fatalf("expected leading CHANGE: rule ahead of Rationale:, got %q", gotDecision)
	}
}
