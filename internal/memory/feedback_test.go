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

func TestRecordFeedbackOccurrencePreservesSignalTypes(t *testing.T) {
	eng, _ := newTestFeedbackEngine(t)
	ctx := context.Background()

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
}

func sampleFeedbackOccurrence(repo string, extra map[string]any) NewMemory {
	return NewMemory{
		Kind:   KindFeedback,
		Title:  "search_content rejects query parameter on regex calls",
		Body:   "search_content rejects query parameter on regex calls\n\nCalling search_content with a regex pattern fails with invalid argument error in go repos.",
		Refs:   []Ref{{Type: RefTag, Value: "repo:" + repo}},
		Author: "mcp",
		Source: "sync",
		Extra:  extra,
	}
}

func TestRecordFeedbackOccurrenceLifecycle(t *testing.T) {
	eng, clk := newTestFeedbackEngine(t)
	ctx := context.Background()

	// Cross-project near-duplicate reinforces one stable ID, unions sources, and
	// backfills missing optional Extra fields without overwriting existing ones.
	first, err := eng.RecordFeedbackOccurrence(ctx, "occ-1", sampleFeedbackOccurrence("proj-a", map[string]any{
		"signal_type":     "error",
		"detail":          "Calling search_content with a regex pattern fails with invalid argument error in go repos.",
		"tool":            "search_content",
		"recarto_version": "1.9.0",
	}))
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Minute)

	second, err := eng.RecordFeedbackOccurrence(ctx, "occ-2", sampleFeedbackOccurrence("proj-b", map[string]any{
		"signal_type":     "error",
		"tool":            "different_tool_must_not_overwrite",
		"severity":        "high",
		"suggested_fix":   "accept regex cleanly",
		"recarto_version": "1.9.1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if !second.Reinforced || second.Deduplicated || second.IssueID != first.IssueID {
		t.Fatalf("second = %+v, want reinforced %s", second, first.IssueID)
	}

	// Idempotent retry of occ-1 before fix must not double-count.
	retryBefore, err := eng.RecordFeedbackOccurrence(ctx, "occ-1", sampleFeedbackOccurrence("proj-c", map[string]any{"signal_type": "error"}))
	if err != nil {
		t.Fatal(err)
	}
	if !retryBefore.Deduplicated || retryBefore.IssueID != first.IssueID {
		t.Fatalf("retryBefore = %+v, want deduplicated %s", retryBefore, first.IssueID)
	}

	assertReinforcedFeedbackState(t, ctx, eng, first.IssueID)
	assertPostFixRetryAndRecurrence(t, ctx, eng, clk, first.IssueID)
}

func assertReinforcedFeedbackState(t *testing.T, ctx context.Context, eng *Engine, issueID string) {
	t.Helper()
	rec, err := eng.GetByID(ctx, issueID)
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
}

func assertPostFixRetryAndRecurrence(t *testing.T, ctx context.Context, eng *Engine, clk *clock.Fake, origID string) {
	t.Helper()
	clk.Advance(time.Minute)
	done, err := eng.ResolveFeedback(ctx, origID, "fixed in commit abc1234")
	if err != nil || !done {
		t.Fatalf("ResolveFeedback = (%v, %v), want (true, nil)", done, err)
	}

	retryAfter, err := eng.RecordFeedbackOccurrence(ctx, "occ-1", sampleFeedbackOccurrence("proj-d", map[string]any{"signal_type": "error"}))
	if err != nil {
		t.Fatal(err)
	}
	if !retryAfter.Deduplicated || retryAfter.IssueID != origID {
		t.Fatalf("retryAfter = %+v, want deduplicated %s", retryAfter, origID)
	}

	clk.Advance(time.Minute)
	reopened, err := eng.RecordFeedbackOccurrence(ctx, "occ-3", sampleFeedbackOccurrence("proj-e", map[string]any{"signal_type": "error"}))
	if err != nil {
		t.Fatal(err)
	}
	if reopened.Reinforced || reopened.Deduplicated || reopened.IssueID == origID {
		t.Fatalf("reopened = %+v, want new open ID != %s", reopened, origID)
	}

	oldRec, err := eng.GetByID(ctx, origID)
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

func TestResolveFeedbackWithResult(t *testing.T) {
	eng, clk := newTestFeedbackEngine(t)
	ctx := context.Background()

	r1, err := eng.RecordFeedbackOccurrence(ctx, "occ-res-1", NewMemory{
		Kind: KindFeedback, Title: "issue one", Body: "issue one\n\ndetail one",
		Author: "mcp", Source: "sync", Extra: map[string]any{"signal_type": "error"},
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := eng.RecordFeedbackOccurrence(ctx, "occ-res-2", NewMemory{
		Kind: KindFeedback, Title: "issue two", Body: "issue two\n\ndetail two",
		Author: "mcp", Source: "sync", Extra: map[string]any{"signal_type": "gap"},
	})
	if err != nil {
		t.Fatal(err)
	}
	learningID, _, _, err := eng.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "normal memory", Body: "not a feedback record", Source: "test",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Resolve with note.
	clk.Advance(time.Minute)
	res1, err := eng.ResolveFeedbackWithResult(ctx, r1.IssueID, "commit abc1234")
	if err != nil {
		t.Fatal(err)
	}
	if res1.Status != FeedbackResolved || res1.FixRef != "commit abc1234" {
		t.Fatalf("res1 = %+v, want resolved with fix_ref", res1)
	}
	rec1, err := eng.GetByID(ctx, r1.IssueID)
	if err != nil {
		t.Fatal(err)
	}
	resolvedAt := rec1.UpdatedAt

	// Repeat resolution with different note and empty note must not overwrite.
	for _, attempt := range []string{"commit ffffff", ""} {
		clk.Advance(time.Minute)
		rep, err := eng.ResolveFeedbackWithResult(ctx, r1.IssueID, attempt)
		if err != nil {
			t.Fatal(err)
		}
		if rep.Status != FeedbackAlreadyFixed || rep.FixRef != "commit abc1234" {
			t.Fatalf("repeat(%q) = %+v, want already_fixed preserving commit abc1234", attempt, rep)
		}
		after, err := eng.GetByID(ctx, r1.IssueID)
		if err != nil {
			t.Fatal(err)
		}
		if after.UpdatedAt != resolvedAt || after.Extra["resolution_note"] != "commit abc1234" {
			t.Fatalf("repeat(%q) mutated row: updated_at=%d (want %d), note=%v", attempt, after.UpdatedAt, resolvedAt, after.Extra["resolution_note"])
		}
	}

	// Resolve without note.
	clk.Advance(time.Minute)
	res2, err := eng.ResolveFeedbackWithResult(ctx, r2.IssueID, "")
	if err != nil {
		t.Fatal(err)
	}
	if res2.Status != FeedbackResolved || res2.FixRef != "" {
		t.Fatalf("res2 = %+v, want resolved with empty fix_ref", res2)
	}

	// Unknown ID and non-feedback ID both report FeedbackNotFound.
	for _, id := range []string{"does-not-exist", learningID} {
		nf, err := eng.ResolveFeedbackWithResult(ctx, id, "ignored")
		if err != nil {
			t.Fatal(err)
		}
		if nf.Status != FeedbackNotFound || nf.FixRef != "" {
			t.Fatalf("resolve(%q) = %+v, want not_found", id, nf)
		}
	}
	nonFB, err := eng.GetByID(ctx, learningID)
	if err != nil || nonFB.Status != "active" {
		t.Fatalf("non-feedback memory status = %v (err=%v), want active", nonFB, err)
	}
}
