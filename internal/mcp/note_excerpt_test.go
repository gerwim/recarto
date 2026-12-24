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
