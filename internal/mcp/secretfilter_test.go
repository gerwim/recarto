package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/secretfilter"
)

func isolateMCPConfig(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("RECARTO_CONFIG", p)
	return p
}

func assertMCPRejected(t *testing.T, err error, secret string) {
	t.Helper()
	if err == nil {
		t.Fatal("expected rejection, got nil")
	}
	var rej *secretfilter.RejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("expected *secretfilter.RejectedError, got %T: %v", err, err)
	}
	if secret != "" && strings.Contains(err.Error(), secret) {
		t.Fatalf("error %q leaked secret %q", err.Error(), secret)
	}
}

func TestMCPRecordMemoryAndBugRejectSecrets(t *testing.T) {
	isolateMCPConfig(t)
	ctx := context.Background()
	a := newWorkspaceApp(t, "main")

	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"

	// record_memory: repo, workspace, routed.
	for _, tc := range []struct {
		name string
		in   RecordMemoryInput
	}{
		{"repo_body", RecordMemoryInput{Kind: "learning", Title: "safe", Body: "leaked " + gh}},
		{"workspace_title", RecordMemoryInput{Kind: "preference", Scope: "workspace", Title: gh, Body: "safe"}},
		{"tags", RecordMemoryInput{Kind: "decision", Title: "safe", Body: "safe", Tags: []string{gh}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := recordMemory(ctx, a, tc.in)
			assertMCPRejected(t, err, gh)
		})
	}

	// record_bug: error_message, root_cause, fix, tags.
	for _, tc := range []struct {
		name string
		in   RecordBugInput
	}{
		{"error_message", RecordBugInput{ErrorMessage: "err " + gh, RootCause: "ok", Fix: "ok"}},
		{"root_cause", RecordBugInput{ErrorMessage: "err", RootCause: "cause " + gh, Fix: "ok"}},
		{"fix", RecordBugInput{ErrorMessage: "err", RootCause: "ok", Fix: "fix " + gh}},
		{"tags", RecordBugInput{ErrorMessage: "err", RootCause: "ok", Fix: "ok", Tags: []string{gh}}},
	} {
		t.Run("bug_"+tc.name, func(t *testing.T) {
			_, err := recordBug(ctx, a, tc.in)
			assertMCPRejected(t, err, gh)
		})
	}

	if len(a.SyncTrigger) != 0 {
		t.Fatalf("SyncTrigger signaled %d times, want 0", len(a.SyncTrigger))
	}
	if recs, err := a.Engine.List(ctx, memory.ListFilter{}); err != nil || len(recs) != 0 {
		t.Fatalf("repo memories = %d, err = %v; want 0", len(recs), err)
	}
	if recs, err := a.Workspace.Engine.List(ctx, memory.ListFilter{}); err != nil || len(recs) != 0 {
		t.Fatalf("workspace memories = %d, err = %v; want 0", len(recs), err)
	}
}

func TestMCPReportRecartoIssueRejectsSecrets(t *testing.T) {
	isolateMCPConfig(t)
	ctx := context.Background()
	a := newTestApp(t, "main")

	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	for _, tc := range []struct {
		name string
		in   ReportRecartoIssueInput
	}{
		{"title", ReportRecartoIssueInput{SignalType: "error", Title: "err " + gh, Detail: "safe"}},
		{"detail", ReportRecartoIssueInput{SignalType: "error", Title: "safe", Detail: "detail " + gh}},
		{"repro", ReportRecartoIssueInput{SignalType: "error", Title: "safe", Detail: "safe", Repro: "repro " + gh}},
		{"suggested_fix", ReportRecartoIssueInput{SignalType: "error", Title: "safe", Detail: "safe", SuggestedFix: "fix " + gh}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := reportRecartoIssue(ctx, a, tc.in)
			assertMCPRejected(t, err, gh)
		})
	}

	fb, err := feedback.Open(a.Clock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fb.Close() }()
	if recs, err := fb.Engine.List(ctx, memory.ListFilter{Kind: memory.KindFeedback}); err != nil || len(recs) != 0 {
		t.Fatalf("feedback memories = %d, err = %v; want 0", len(recs), err)
	}
}

func TestMCPRateMemoryBatchAndVerdictsRejectSecrets(t *testing.T) {
	isolateMCPConfig(t)
	ctx := context.Background()
	a := newTestApp(t, "main")

	id1, _, _, err := a.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Title: "m1", Body: "first safe memory", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}
	id2, _, _, err := a.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Title: "m2", Body: "second safe memory", Branch: "main"})
	if err != nil {
		t.Fatal(err)
	}

	passphrase := "Correct Horse Battery Staple 29!"
	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"

	// All 4 verdicts reject secrets in reason.
	for _, verdict := range []string{"outdated", "incorrect", "verified", "noisy"} {
		_, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
			Items: []RateMemoryItemInput{
				{ID: id1, Verdict: verdict, Reason: `password = "` + passphrase + `"`},
			},
		})
		assertMCPRejected(t, err, passphrase)
	}

	// Batch [safeItem, unsafeItem] must reject atomically before persisting item 0.
	_, err = rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{
			{ID: id1, Verdict: "verified", Reason: "looks good"},
			{ID: id2, Verdict: "outdated", Reason: "stale", Replacement: &RateReplacementInput{Body: "new " + gh}},
		},
	})
	assertMCPRejected(t, err, gh)

	if len(a.SyncTrigger) != 0 {
		t.Fatalf("SyncTrigger signaled %d times, want 0", len(a.SyncTrigger))
	}
	rec1, err := a.Engine.GetByID(ctx, id1)
	if err != nil || rec1.UpvoteCount != 0 {
		t.Fatalf("item 0 was persisted despite batch rejection: %+v, err=%v", rec1, err)
	}
}

func TestMCPAllowlistToggleAndNoBypassSchema(t *testing.T) {
	ctx := context.Background()
	a := newTestApp(t, "main")
	cfg := isolateMCPConfig(t)

	// No MCP tool schema exposes allow_secret or any secret bypass parameter.
	tools := listTools(t, a)
	for name, tl := range tools {
		raw, err := json.Marshal(tl.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(raw)), "allow_secret") {
			t.Fatalf("tool %s schema unexpectedly exposes allow_secret: %s", name, string(raw))
		}
	}

	// Allowlisted placeholders succeed across write tools.
	out, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "learning", Title: "pm_card_visa", Body: "commit 4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		Tags: []string{"<token>"},
	})
	if err != nil || out.ID == "" {
		t.Fatalf("allowlisted recordMemory failed: %v", err)
	}
	if _, err := recordBug(ctx, a, RecordBugInput{
		ErrorMessage: "err", RootCause: "019ea406-9b42-7678-8de3-74ca8cfda043", Fix: "REDACTED",
	}); err != nil {
		t.Fatalf("allowlisted recordBug failed: %v", err)
	}
	if _, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
		SignalType: "error", Title: "example", Detail: "https://" + "user:pass@example.com/path",
	}); err != nil {
		t.Fatalf("allowlisted reportRecartoIssue failed: %v", err)
	}
	if _, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{{ID: out.ID, Verdict: "verified", Reason: "uses ${API_KEY}"}},
	}); err != nil {
		t.Fatalf("allowlisted rateMemory failed: %v", err)
	}

	// Disabling secret-filter in config allows MCP writes; re-enabling blocks them.
	gh := "ghp_" + "A1b2C3d4E5f6G7h8I9j0K1l2M3n4O5p6"
	if err := os.WriteFile(cfg, []byte("secret-filter = false\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "learning", Title: "off", Body: gh}); err != nil {
		t.Fatalf("recordMemory with secret-filter=false failed: %v", err)
	}

	if err := os.WriteFile(cfg, []byte("secret-filter = true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = recordMemory(ctx, a, RecordMemoryInput{Kind: "learning", Title: "on", Body: gh})
	assertMCPRejected(t, err, gh)
}
