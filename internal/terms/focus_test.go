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
		{"I want to understand the behavior.\r\nFix the retry policy.", "Fix the retry policy."},
		{"The API throttled our client. How do we decide how long to wait?", "The API throttled our client. How do we decide how long to wait?"},
		{"An invoice was sent twice. " + question + " Please explain.", "An invoice was sent twice. " + question},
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
