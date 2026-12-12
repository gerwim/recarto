package memory

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/secretfilter"
	"github.com/gerwim/recarto/internal/store"
)

func newTestFeedbackEngine(t *testing.T) (*Engine, *clock.Fake) {
	t.Helper()
	t.Setenv("RECARTO_SEMANTIC", "0")
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
	return New(st, ledger.New(st), clk), clk
}

func TestRecordFeedbackOccurrenceLifecycle(t *testing.T) {
	eng, clk := newTestFeedbackEngine(t)
	ctx := context.Background()

	// All 4 signal types are preserved with their details and version metadata.
	typeCases := []struct {
		st     string
		title  string
		detail string
	}{
		{"error", "parser crashes on malformed unicode", "Opening a file with lone UTF-16 surrogates throws an unhandled error."},
		{"quality", "recall ranks stale docs above code", "Querying authentication middleware returns archived migration notes first."},
		{"friction", "flag order breaks subcommand parsing", "Putting --verbose before the subcommand name fails without a hint."},
		{"gap", "missing swift language grammar support", "Indexing an iOS repository skips every .swift file silently."},
	}
	for _, tc := range typeCases {
		res, err := eng.RecordFeedbackOccurrence(ctx, "occ-type-"+tc.st, NewMemory{
			Kind:   KindFeedback,
			Title:  tc.title,
			Body:   tc.title + "\n\n" + tc.detail,
			Refs:   []Ref{{Type: RefTag, Value: "repo:alpha"}},
			Author: "mcp",
			Source: "sync",
			Extra: map[string]any{
				"signal_type":     tc.st,
				"detail":          tc.detail,
				"tool":            "search_content",
				"severity":        "medium",
				"repro":           "call-" + tc.st,
				"suggested_fix":   "fix-" + tc.st,
				"recarto_version": "1.9.0",
			},
		})
		if err != nil {
			t.Fatalf("type %s: %v", tc.st, err)
		}
		if res.Reinforced || res.Deduplicated || res.IssueID == "" {
			t.Fatalf("type %s: unexpected result %+v", tc.st, res)
		}
		rec, err := eng.GetByID(ctx, res.IssueID)
		if err != nil || rec == nil {
			t.Fatalf("GetByID(%s): %v", res.IssueID, err)
		}
		if rec.Extra["signal_type"] != tc.st || rec.Extra["recarto_version"] != "1.9.0" || rec.Extra["repro"] != "call-"+tc.st {
			t.Fatalf("type %s: extra mismatch: %+v", tc.st, rec.Extra)
		}
	}

	// Cross-project near-duplicate reinforces one stable ID, unions sources, and
	// backfills missing optional Extra fields without overwriting existing ones.
	first, err := eng.RecordFeedbackOccurrence(ctx, "occ-1", NewMemory{
		Kind:   KindFeedback,
		Title:  "search_content rejects query parameter on regex calls",
		Body:   "search_content rejects query parameter on regex calls\n\nCalling search_content with a regex pattern fails with invalid argument error in go repos.",
		Refs:   []Ref{{Type: RefTag, Value: "repo:proj-a"}},
		Author: "mcp",
		Source: "sync",
		Extra: map[string]any{
			"signal_type":     "error",
			"detail":          "Calling search_content with a regex pattern fails with invalid argument error in go repos.",
			"tool":            "search_content",
			"recarto_version": "1.9.0",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)

	second, err := eng.RecordFeedbackOccurrence(ctx, "occ-2", NewMemory{
		Kind:   KindFeedback,
		Title:  "search_content rejects query parameter on regex calls",
		Body:   "search_content rejects query parameter on regex calls\n\nCalling search_content with a regex pattern fails with invalid argument error in go repos.",
		Refs:   []Ref{{Type: RefTag, Value: "repo:proj-b"}},
		Author: "mcp",
		Source: "sync",
		Extra: map[string]any{
			"signal_type":     "error",
			"tool":            "different_tool_must_not_overwrite",
			"severity":        "high",
			"suggested_fix":   "accept regex cleanly",
			"recarto_version": "1.9.1",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !second.Reinforced || second.Deduplicated || second.IssueID != first.IssueID {
		t.Fatalf("second = %+v, want reinforced %s", second, first.IssueID)
	}

	// Idempotent retry of occ-1 before fix must not double-count.
	retryBefore, err := eng.RecordFeedbackOccurrence(ctx, "occ-1", NewMemory{
		Kind:   KindFeedback,
		Title:  "search_content rejects query parameter on regex calls",
		Body:   "search_content rejects query parameter on regex calls\n\nCalling search_content with a regex pattern fails with invalid argument error in go repos.",
		Refs:   []Ref{{Type: RefTag, Value: "repo:proj-c"}},
		Author: "mcp",
		Source: "sync",
		Extra:  map[string]any{"signal_type": "error"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !retryBefore.Deduplicated || retryBefore.IssueID != first.IssueID {
		t.Fatalf("retryBefore = %+v, want deduplicated %s", retryBefore, first.IssueID)
	}

	rec, err := eng.GetByID(ctx, first.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ReinforcementCount != 1 {
		t.Fatalf("reinforcement_count = %d, want 1", rec.ReinforcementCount)
	}
	if rec.Extra["tool"] != "search_content" || rec.Extra["severity"] != "high" || rec.Extra["suggested_fix"] != "accept regex cleanly" {
		t.Fatalf("extra backfill mismatch: %+v", rec.Extra)
	}
	refSet := map[string]bool{}
	for _, r := range rec.Refs {
		refSet[r.Value] = true
	}
	if !refSet["repo:proj-a"] || !refSet["repo:proj-b"] || refSet["repo:proj-c"] {
		t.Fatalf("refs = %+v, want proj-a and proj-b only", rec.Refs)
	}

	// Fix the central report.
	clk.Advance(time.Minute)
	done, err := eng.ResolveFeedback(ctx, first.IssueID, "fixed in commit abc1234")
	if err != nil || !done {
		t.Fatalf("ResolveFeedback = (%v, %v), want (true, nil)", done, err)
	}

	// Retry of already-accepted occ-1 AFTER fix must be an idempotent no-op.
	retryAfter, err := eng.RecordFeedbackOccurrence(ctx, "occ-1", NewMemory{
		Kind:   KindFeedback,
		Title:  "search_content rejects query parameter on regex calls",
		Body:   "search_content rejects query parameter on regex calls\n\nCalling search_content with a regex pattern fails with invalid argument error in go repos.",
		Refs:   []Ref{{Type: RefTag, Value: "repo:proj-d"}},
		Author: "mcp",
		Source: "sync",
		Extra:  map[string]any{"signal_type": "error"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !retryAfter.Deduplicated || retryAfter.IssueID != first.IssueID {
		t.Fatalf("retryAfter = %+v, want deduplicated %s", retryAfter, first.IssueID)
	}

	// Fresh occurrence after fix gets a NEW open ID; resolved report stays intact.
	clk.Advance(time.Minute)
	reopened, err := eng.RecordFeedbackOccurrence(ctx, "occ-3", NewMemory{
		Kind:   KindFeedback,
		Title:  "search_content rejects query parameter on regex calls",
		Body:   "search_content rejects query parameter on regex calls\n\nCalling search_content with a regex pattern fails with invalid argument error in go repos.",
		Refs:   []Ref{{Type: RefTag, Value: "repo:proj-e"}},
		Author: "mcp",
		Source: "sync",
		Extra:  map[string]any{"signal_type": "error"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Reinforced || reopened.Deduplicated || reopened.IssueID == first.IssueID {
		t.Fatalf("reopened = %+v, want new open ID != %s", reopened, first.IssueID)
	}

	oldRec, err := eng.GetByID(ctx, first.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	if oldRec.Status != "resolved" || oldRec.ReinforcementCount != 1 || oldRec.Extra["resolution_note"] != "fixed in commit abc1234" {
		t.Fatalf("resolved report mutated: status=%s count=%d extra=%+v", oldRec.Status, oldRec.ReinforcementCount, oldRec.Extra)
	}
	newRec, err := eng.GetByID(ctx, reopened.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	if newRec.Status != "active" || newRec.ReinforcementCount != 0 {
		t.Fatalf("new open report = (status=%s count=%d), want (active, 0)", newRec.Status, newRec.ReinforcementCount)
	}
}

func TestRecordFeedbackOccurrenceRejectsSecrets(t *testing.T) {
	eng, _ := newTestFeedbackEngine(t)
	ctx := context.Background()

	_, err := eng.RecordFeedbackOccurrence(ctx, "occ-secret", NewMemory{
		Kind:   KindFeedback,
		Title:  "leaked token",
		Body:   "leaked token\n\ntoken is ghp_1234567890abcdefghijklmnopqrstuvwxyz",
		Author: "mcp",
		Source: "sync",
		Extra:  map[string]any{"signal_type": "error"},
	})
	var rej *secretfilter.RejectedError
	if !errors.As(err, &rej) {
		t.Fatalf("expected secretfilter.RejectedError, got %v", err)
	}
	var count int
	if err := eng.st.DB.QueryRow(`SELECT COUNT(*) FROM issue_occurrences`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("issue_occurrences count = %d, want 0 after secret rejection", count)
	}
}
