package terms

import (
	"strings"
	"testing"
)

func TestFocus(t *testing.T) {
	const question = "Which code prevents double charges?"
	const framing = "Please look at the current implementation."
	for _, tc := range []struct{ prompt, want string }{
		{"", ""},
		{"Sync.Worker()", "Sync.Worker()"},
		{"How do we count files?", "How do we count files?"},
		{"What changed? Can you please explain?", "What changed?"},
		{"Please explain. No edits.", "Please explain. No edits."},
		{"How does streaming work? No edits.", "How does streaming work?"},
		{framing + "\n" + question + " Please include file names and line numbers.", question},
		{"I need a bit of help with this repository. Before making any changes please take a careful look at the current implementation and explain it to me. How do refunds work? Please include the most relevant source locations and briefly explain the logic.", "How do refunds work?"},
		{"I want to understand the behavior.\r\nFix the retry policy.", "Fix the retry policy."},
		{"The API throttled our client. How do we decide how long to wait?", "The API throttled our client. How do we decide how long to wait?"},
		{"An invoice was sent twice. " + question + " Please explain.", "An invoice was sent twice. " + question},
		{"I gave the response just a new destination. Why did the browser get a temporary 302?", "I gave the response just a new destination. Why did the browser get a temporary 302?"},
		{"My request failed on a new path check. Why did the server reject it?", "My request failed on a new path check. Why did the server reject it?"},
		{framing + " How do refunds work? Where are retries handled?", "How do refunds work? Where are retries handled?"},
		{"How does billing work? Please inspect the current sources.", "How does billing work?"},
		{framing + " Où sont les factures des clients ?", "Où sont les factures des clients ?"},
	} {
		got := Focus(tc.prompt)
		if got != tc.want {
			t.Errorf("Focus(%q) = %q, want %q", tc.prompt, got, tc.want)
		}
	}
}

func TestFocusPreservesSpecificClues(t *testing.T) {
	for _, clue := range []string{"billing.go", "task_context", "HTTP", "Agent.Run", "parseValue", "PaymentPolicy", "2049", "v1.2.3", "`show`", "\"brief\"", "server/agent", "C:\\repo", "Name=short"} {
		prompt := "Please review " + clue + ". How does billing work? Give me a brief answer."
		got := Focus(prompt)
		if !strings.Contains(got, clue) || !strings.Contains(got, "billing work?") {
			t.Errorf("lost %q in %q", clue, got)
		}
	}
}

func TestFocusKeepsTheLiteralAndDropsSecondaryInstructions(t *testing.T) {
	const prompt = "When does the client give up after 5 retries?"
	const guidance = " Also include the earlier decision about this code."
	if got := Focus(prompt + guidance); got != prompt {
		t.Errorf("dropped a constraint or mixed retrieval instructions into code: %q", got)
	}
	for _, s := range []string{"Only inspect api/transport.go.", "Do not change Handler.Send.", "Where is the retry count initialized?"} {
		if got := Focus(prompt + " " + s); !strings.Contains(got, s) {
			t.Errorf("dropped %q from %q", s, got)
		}
	}
}

func TestFocusRemovesOnlyAFramingLead(t *testing.T) {
	const q = "Where does the HTTP client decide to retry?"
	for _, lead := range []string{"Quick question: ", "In particular, ", "Please help, ", "For this project, "} {
		if got := Focus(lead + q); got != q {
			t.Errorf("%q: got %q", lead, got)
		}
	}
	for _, lead := range []string{"For PostgreSQL, ", "In production, ", "Without retries, ", "In v1.2, ", "After a timeout: ", "In api/client.go, ", "Exclude tests, "} {
		if got := Focus(lead + q); got != lead+q {
			t.Errorf("lost qualifier %q in %q", lead, got)
		}
	}
}

func TestFocusKeepsTheSubjectOfAFollowUp(t *testing.T) {
	for _, prompt := range []string{
		"Does the suffix of a filesystem path include the period? What if the only dot is the first character?",
		"Can a project change its default timezone? Which value wins?",
		"Are edits to an invoice included in the release? What about cancellations?",
		"Should a review include discounts on the order? Who approves them?",
	} {
		got := Focus("Quick question. " + prompt + " Please include file names and line numbers.")
		if got != prompt || Focus(got) != got {
			t.Errorf("Focus lost a question: got %q, want %q", got, prompt)
		}
	}
	const main = "What happens to payments?"
	for _, extra := range []string{"Can you please explain the current behavior?", "Could you please help me figure something out?"} {
		if got := Focus(main + " " + extra); got != main {
			t.Errorf("retained framing: %q", got)
		}
	}
}
