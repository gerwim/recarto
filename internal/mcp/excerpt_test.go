package mcp

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestTaskExcerpt(t *testing.T) {
	intro := strings.Repeat("Unrelated assembly details. ", 22)
	const answer = "Do not switch the HTTPServer port at runtime."
	body := intro + answer
	for _, tc := range []struct{ text, hint, want string }{
		{answer, "port", answer},
		{body, "How does the http server switch ports?", excerptMarker + answer},
		{intro + "uses only the HTTP handler.\r\n" + answer, "HTTPServer", excerptMarker + answer},
		{intro + "Resolve the URL.", "Which URLs?", excerptMarker + "Resolve the URL."},
		{body, "an unrelated assembly", taskPreview(body)},
		{body, "Where is the object?", taskPreview(body)},
		{body, "", taskPreview(body)},
	} {
		if got := taskExcerpt(tc.text, tc.hint); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.hint, got, tc.want)
		}
	}
}

func TestExcerptUTF8AndFit(t *testing.T) {
	text := strings.Repeat("苹🌕", 70) + " RésuméWriter " + strings.Repeat("é月", 90)
	short := taskExcerpt(text, "resume writer")
	if !strings.HasPrefix(short, "… ") || !strings.HasSuffix(short, "…") || !strings.Contains(short, "RésuméWriter") ||
		!utf8.ValidString(short) || len(short) > previewBytes+len("…") {
		t.Errorf("excerpt = %q", short)
	}
	for budget := 1; budget <= len(text); budget++ {
		got := fitMemory(text, "resume writer", budget, func(s string) bool { return len(s) <= budget })
		if len(got) > budget || !utf8.ValidString(got) {
			t.Fatalf("budget %d, got %q", budget, got)
		}
		if budget >= 64 && !strings.Contains(got, "RésuméWriter") {
			t.Fatalf("lost match at budget %d: %q", budget, got)
		}
	}
}
