package memory

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

func newTestEngineWithFakeClock(t *testing.T) (*Engine, *store.Store, *clock.Fake) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	clk := clock.NewFake(time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC))
	e := New(st, ledger.New(st), clk)
	e.emb = nil
	return e, st, clk
}

func TestRateValidation(t *testing.T) {
	ctx := context.Background()
	e, _, _ := newTestEngineWithFakeClock(t)

	cases := []struct {
		name string
		in   RateInput
	}{
		{"empty id", RateInput{SessionID: "s1", Verdict: VerdictVerified}},
		{"empty session", RateInput{ID: "m1", Verdict: VerdictVerified}},
		{"invalid verdict", RateInput{ID: "m1", SessionID: "s1", Verdict: "bogus"}},
		{"outdated empty reason", RateInput{ID: "m1", SessionID: "s1", Verdict: VerdictOutdated, Reason: "   "}},
		{"incorrect empty reason", RateInput{ID: "m1", SessionID: "s1", Verdict: VerdictIncorrect, Reason: ""}},
		{"replacement on verified", RateInput{ID: "m1", SessionID: "s1", Verdict: VerdictVerified, Replacement: &RateReplacement{Body: "x"}}},
		{"replacement on noisy", RateInput{ID: "m1", SessionID: "s1", Verdict: VerdictNoisy, Replacement: &RateReplacement{Body: "x"}}},
		{"empty replacement body", RateInput{ID: "m1", SessionID: "s1", Verdict: VerdictOutdated, Reason: "old", Replacement: &RateReplacement{Body: "  "}}},
		{"invalid replacement kind", RateInput{ID: "m1", SessionID: "s1", Verdict: VerdictOutdated, Reason: "old", Replacement: &RateReplacement{Body: "new", Kind: "bogus"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := e.Rate(ctx, tc.in); err == nil {
				t.Fatal("expected validation error, got nil")
			}
		})
	}

	res, err := e.Rate(ctx, RateInput{ID: "missing-id", SessionID: "s1", Verdict: VerdictVerified})
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != RateActionNotFound {
		t.Fatalf("action = %q, want not_found", res.Action)
	}
}

func TestRateSameSessionIdempotencyAndVerdictChange(t *testing.T) {
	ctx := context.Background()
	e, st, _ := newTestEngineWithFakeClock(t)

	id, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "rate target", Body: "use WAL mode for sqlite", Author: "t", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Clear initial outbox entry so we can observe outbox writes from Rate.
	if _, err := st.DB.Exec(`DELETE FROM memory_sync_outbox`); err != nil {
		t.Fatal(err)
	}

	r1, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictNoisy, Reason: "too verbose"})
	if err != nil || r1.Action != RateActionNoisy {
		t.Fatalf("r1 = %+v, err = %v", r1, err)
	}
	var outboxCount int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM memory_sync_outbox WHERE memory_id = ?`, id).Scan(&outboxCount); err != nil || outboxCount != 1 {
		t.Fatalf("outboxCount = %d, err = %v", outboxCount, err)
	}
	if _, err := st.DB.Exec(`DELETE FROM memory_sync_outbox`); err != nil {
		t.Fatal(err)
	}

	// Exact same (verdict, reason) in same session is a no-op.
	r2, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictNoisy, Reason: "too verbose"})
	if err != nil || r2.Action != RateActionUnchanged {
		t.Fatalf("r2 = %+v, err = %v", r2, err)
	}
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM memory_sync_outbox WHERE memory_id = ?`, id).Scan(&outboxCount); err != nil || outboxCount != 0 {
		t.Fatalf("expected no outbox entry on unchanged repeat, got %d", outboxCount)
	}

	// Changing verdict in same session under frozen clock replaces prior contribution cleanly.
	r3, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictVerified})
	if err != nil || r3.Action != RateActionVerified {
		t.Fatalf("r3 = %+v, err = %v", r3, err)
	}
	rec, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if rec.UpvoteCount != 1 || rec.NoiseCount != 0 || rec.DownvoteCount != 0 {
		t.Fatalf("counts = up:%d noise:%d down:%d, want 1/0/0", rec.UpvoteCount, rec.NoiseCount, rec.DownvoteCount)
	}
	if rec.Confidence != 1.0 {
		t.Fatalf("confidence = %v, want 1.0 (never decremented)", rec.Confidence)
	}

	// Negative feedback never decrements confidence.
	if _, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictIncorrect, Reason: "wrong flag"}); err != nil {
		t.Fatal(err)
	}
	rec, _ = e.GetByID(ctx, id)
	if rec.Confidence != 1.0 || rec.UpvoteCount != 0 || rec.DownvoteCount != 1 || rec.ActiveDisputeCount != 1 {
		t.Fatalf("after change to incorrect: conf=%v up=%d down=%d active=%d", rec.Confidence, rec.UpvoteCount, rec.DownvoteCount, rec.ActiveDisputeCount)
	}
}

func TestRateInlineReplacementNearDupAndInheritance(t *testing.T) {
	ctx := context.Background()
	e, st, _ := newTestEngineWithFakeClock(t)

	origBody := "always pass timeout flag when running integration tests in ci pipeline"
	origID, _, _, err := e.Record(ctx, NewMemory{
		Kind:   KindDecision,
		Title:  "ci timeout flag",
		Body:   origBody,
		Refs:   []Ref{{Type: RefFile, Value: "internal/ci/run.go"}, {Type: RefTag, Value: "ci"}},
		Author: "t",
		Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Give target an upvote to verify votes are NOT copied to replacement.
	if _, err := e.Rate(ctx, RateInput{ID: origID, SessionID: "s-up", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}

	repBody := "always pass timeout flag when running integration tests in local pipeline"
	if j := jaccard(shingleSet(origBody), shingleSet(repBody)); j < dedupThreshold {
		t.Fatalf("test invariant broken: jaccard = %.2f < %.2f", j, dedupThreshold)
	}

	res, err := e.Rate(ctx, RateInput{
		ID:        origID,
		SessionID: "s1",
		Verdict:   VerdictOutdated,
		Reason:    "changed to local pipeline",
		Replacement: &RateReplacement{
			Body:        repBody,
			Title:       "local timeout flag",
			InheritRefs: true,
			Author:      "t",
			Source:      "mcp",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Action != RateActionSuperseded || res.ReplacementID == "" || res.ReplacementID == origID {
		t.Fatalf("res = %+v", res)
	}

	orig, _ := e.GetByID(ctx, origID)
	if orig.Status != "superseded" || orig.SupersededBy != res.ReplacementID {
		t.Fatalf("orig = status:%s superseded_by:%s", orig.Status, orig.SupersededBy)
	}
	rep, _ := e.GetByID(ctx, res.ReplacementID)
	if rep.Kind != KindDecision || rep.SupersedesID != origID {
		t.Fatalf("rep kind=%s supersedes_id=%s", rep.Kind, rep.SupersedesID)
	}
	if rep.UpvoteCount != 0 || len(rep.Votes) != 0 {
		t.Fatalf("replacement must not inherit votes: up=%d votes=%d", rep.UpvoteCount, len(rep.Votes))
	}
	if len(rep.Refs) != 2 {
		t.Fatalf("expected 2 inherited refs, got %+v", rep.Refs)
	}

	// Exact repeat in same session returns unchanged with existing ReplacementID and no extra row.
	if _, err := st.DB.Exec(`DELETE FROM memory_sync_outbox`); err != nil {
		t.Fatal(err)
	}
	repRepeat, err := e.Rate(ctx, RateInput{
		ID:        origID,
		SessionID: "s1",
		Verdict:   VerdictOutdated,
		Reason:    "changed to local pipeline",
		Replacement: &RateReplacement{
			Body:        repBody,
			Title:       "local timeout flag",
			InheritRefs: true,
		},
	})
	if err != nil || repRepeat.Action != RateActionUnchanged || repRepeat.ReplacementID != res.ReplacementID {
		t.Fatalf("repRepeat = %+v, err = %v", repRepeat, err)
	}
	var outboxCount int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM memory_sync_outbox`).Scan(&outboxCount); err != nil || outboxCount != 0 {
		t.Fatalf("expected 0 outbox rows on repeated replacement, got %d", outboxCount)
	}

	// Replacing an already-superseded memory from a different session is rejected cleanly.
	if _, err := e.Rate(ctx, RateInput{
		ID:        origID,
		SessionID: "s2",
		Verdict:   VerdictOutdated,
		Reason:    "another reason",
		Replacement: &RateReplacement{
			Body: "something else",
		},
	}); err == nil {
		t.Fatal("expected error replacing already-superseded memory from another session")
	}

	// Replacing a done todo is rejected cleanly.
	todoID, _, _, err := e.Record(ctx, NewMemory{Kind: KindTodo, Title: "todo", Body: "finish task", Author: "t", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`UPDATE memories SET status = 'done' WHERE id = ?`, todoID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{
		ID:          todoID,
		SessionID:   "s1",
		Verdict:     VerdictOutdated,
		Reason:      "done",
		Replacement: &RateReplacement{Body: "new todo"},
	}); err == nil {
		t.Fatal("expected error replacing done memory")
	}
}

func TestRateDisputeAutoArchiveAndRestore(t *testing.T) {
	ctx := context.Background()
	e, st, clk := newTestEngineWithFakeClock(t)

	id, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "dispute target", Body: "unique_token_dispute_target_xyz", Author: "t", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Invalid threshold falls back to 2.
	t.Setenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD", "0")
	if got := DisputeArchiveThreshold(); got != 2 {
		t.Fatalf("DisputeArchiveThreshold = %d, want 2", got)
	}
	t.Setenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD", "abc")
	if got := DisputeArchiveThreshold(); got != 2 {
		t.Fatalf("DisputeArchiveThreshold = %d, want 2", got)
	}
	t.Setenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD", "")

	// 1st dispute -> active, disputed.
	r1, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "stale v1"})
	if err != nil || r1.Action != RateActionDisputed || r1.ActiveDisputes != 1 || r1.DisputeThreshold != 2 {
		t.Fatalf("r1 = %+v, err = %v", r1, err)
	}

	// 2nd distinct session dispute -> auto_archived, removed from FTS.
	clk.Advance(time.Second)
	r2, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s2", Verdict: VerdictIncorrect, Reason: "wrong behavior"})
	if err != nil || r2.Action != RateActionAutoArchived {
		t.Fatalf("r2 = %+v, err = %v", r2, err)
	}
	rec, _ := e.GetByID(ctx, id)
	if rec.Status != "archived" || !rec.DisputeArchived {
		t.Fatalf("status=%s dispute_archived=%v", rec.Status, rec.DisputeArchived)
	}
	var ftsCount int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM memories_fts WHERE memory_id = ?`, id).Scan(&ftsCount); err != nil || ftsCount != 0 {
		t.Fatalf("ftsCount = %d, want 0", ftsCount)
	}

	// Changing one disputing session to noisy drops active disputes to 1 < 2 -> restored & re-indexed.
	clk.Advance(time.Second)
	r3, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s2", Verdict: VerdictNoisy})
	if err != nil || r3.Action != RateActionRestored {
		t.Fatalf("r3 = %+v, err = %v", r3, err)
	}
	rec, _ = e.GetByID(ctx, id)
	if rec.Status != "active" || rec.DisputeArchived || rec.ActiveDisputeCount != 1 {
		t.Fatalf("after restore: status=%s da=%v active=%d", rec.Status, rec.DisputeArchived, rec.ActiveDisputeCount)
	}
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM memories_fts WHERE memory_id = ?`, id).Scan(&ftsCount); err != nil || ftsCount != 1 {
		t.Fatalf("ftsCount after restore = %d, want 1", ftsCount)
	}

	// Verified heals remaining dispute.
	clk.Advance(time.Second)
	r4, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s3", Verdict: VerdictVerified})
	if err != nil || r4.Action != RateActionVerified {
		t.Fatalf("r4 = %+v, err = %v", r4, err)
	}
	rec, _ = e.GetByID(ctx, id)
	if rec.ActiveDisputeCount != 0 || rec.DisputedAt != 0 || rec.DisputeReason != "" {
		t.Fatalf("expected healed dispute, got active=%d at=%d reason=%q", rec.ActiveDisputeCount, rec.DisputedAt, rec.DisputeReason)
	}

	// Threshold > 16 (e.g. 20) works cleanly.
	t.Setenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD", "20")
	for i := 0; i < 19; i++ {
		clk.Advance(time.Millisecond)
		ri, err := e.Rate(ctx, RateInput{ID: id, SessionID: "sess-" + string(rune('a'+i)), Verdict: VerdictOutdated, Reason: "stale"})
		if err != nil || ri.Action != RateActionDisputed {
			t.Fatalf("dispute %d: %+v, err=%v", i+1, ri, err)
		}
	}
	clk.Advance(time.Millisecond)
	r20, err := e.Rate(ctx, RateInput{ID: id, SessionID: "sess-20", Verdict: VerdictOutdated, Reason: "stale"})
	if err != nil || r20.Action != RateActionAutoArchived {
		t.Fatalf("20th dispute: %+v, err=%v", r20, err)
	}

	// Pinned memories never auto-archive.
	t.Setenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD", "2")
	pinID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindPreference, Title: "pinned", Body: "pinned rule", Pinned: true, Author: "t", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"p1", "p2"} {
		rp, err := e.Rate(ctx, RateInput{ID: pinID, SessionID: s, Verdict: VerdictOutdated, Reason: "still pinned"})
		if err != nil || rp.Action != RateActionDisputed {
			t.Fatalf("pinned dispute %s: %+v, err=%v", s, rp, err)
		}
	}
	pinRec, _ := e.GetByID(ctx, pinID)
	if pinRec.Status != "active" || pinRec.ActiveDisputeCount != 2 {
		t.Fatalf("pinned rec status=%s active=%d", pinRec.Status, pinRec.ActiveDisputeCount)
	}

	// Compaction-archived (dispute_archived=0) is never auto-restored by verified.
	compID, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "comp", Body: "compacted", Author: "t", Source: "cli"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec(`UPDATE memories SET status = 'archived', dispute_archived = 0 WHERE id = ?`, compID); err != nil {
		t.Fatal(err)
	}
	rv, err := e.Rate(ctx, RateInput{ID: compID, SessionID: "s1", Verdict: VerdictVerified})
	if err != nil || rv.Action != RateActionVerified {
		t.Fatalf("compacted verify: %+v, err=%v", rv, err)
	}
	compRec, _ := e.GetByID(ctx, compID)
	if compRec.Status != "archived" {
		t.Fatalf("compaction-archived status = %s, want archived", compRec.Status)
	}

	// ListDisputed returns only active disputed memories (here pinID).
	disputed, err := e.ListDisputed(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(disputed) != 1 || disputed[0].ID != pinID {
		t.Fatalf("ListDisputed = %+v, want [%s]", disputed, pinID)
	}
}

func TestRateSameMillisecondReplacementSyncConvergence(t *testing.T) {
	ctx := context.Background()
	origin, _, _ := newTestEngineWithFakeClock(t)
	peer, _, _ := newTestEngineWithFakeClock(t)

	// 1) Engine.Rate inline replacement under frozen clock.
	id, _, _, err := origin.Record(ctx, NewMemory{
		Kind: KindDecision, Body: "always pass timeout flag when running integration tests in ci pipeline",
	})
	if err != nil {
		t.Fatal(err)
	}
	before, _ := origin.GetByID(ctx, id)
	if _, _, err := peer.SyncApply(ctx, ToWireRecord(before)); err != nil {
		t.Fatal(err)
	}
	res, err := origin.Rate(ctx, RateInput{
		ID: id, SessionID: "s1", Verdict: VerdictOutdated, Reason: "pipeline changed",
		Replacement: &RateReplacement{Body: "always pass timeout flag when running integration tests in local pipeline"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pending, _ := origin.PendingPush(ctx)
	for _, item := range pending {
		if _, _, err := peer.SyncApply(ctx, item.Record); err != nil {
			t.Fatal(err)
		}
	}
	after, _ := peer.GetByID(ctx, id)
	if after.Status != "superseded" || after.SupersededBy != res.ReplacementID {
		t.Fatalf("peer target remains status=%s superseded_by=%q (before=%d after=%d)",
			after.Status, after.SupersededBy, before.UpdatedAt, after.UpdatedAt)
	}

	// 2) record_memory(supersedes_id=...) under frozen clock.
	id2, _, _, err := origin.Record(ctx, NewMemory{
		Kind: KindLearning, Body: "use legacy flag foo when building target",
	})
	if err != nil {
		t.Fatal(err)
	}
	before2, _ := origin.GetByID(ctx, id2)
	if _, _, err := peer.SyncApply(ctx, ToWireRecord(before2)); err != nil {
		t.Fatal(err)
	}
	repID2, _, _, err := origin.Record(ctx, NewMemory{
		Kind: KindLearning, Body: "use modern flag bar when building target", SupersedesID: id2,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending2, _ := origin.PendingPush(ctx)
	for _, item := range pending2 {
		if _, _, err := peer.SyncApply(ctx, item.Record); err != nil {
			t.Fatal(err)
		}
	}
	after2, _ := peer.GetByID(ctx, id2)
	if after2.Status != "superseded" || after2.SupersededBy != repID2 {
		t.Fatalf("peer target2 remains status=%s superseded_by=%q", after2.Status, after2.SupersededBy)
	}

	// 3) Engine.Rate inline replacement when target's updated_at is ahead of local clock.
	futureAt := origin.clk.Now().UnixMilli() + 60_000
	skewRateID := "skew-rate-target"
	skewRateRec := ToWireRecord(&Record{
		ID: skewRateID, Kind: KindDecision, Title: "skew rate",
		Body: "configure timeout parameter alpha for remote worker pool",
		CreatedAt: futureAt, UpdatedAt: futureAt, Status: "active", Confidence: 1.0,
	})
	if _, _, err := origin.SyncApply(ctx, skewRateRec); err != nil {
		t.Fatal(err)
	}
	if _, _, err := peer.SyncApply(ctx, skewRateRec); err != nil {
		t.Fatal(err)
	}
	res3, err := origin.Rate(ctx, RateInput{
		ID: skewRateID, SessionID: "s-skew", Verdict: VerdictOutdated, Reason: "skewed clock",
		Replacement: &RateReplacement{Body: "configure timeout parameter beta for remote worker pool"},
	})
	if err != nil {
		t.Fatal(err)
	}
	pending3, _ := origin.PendingPush(ctx)
	for _, item := range pending3 {
		if _, _, err := peer.SyncApply(ctx, item.Record); err != nil {
			t.Fatal(err)
		}
	}
	after3, _ := peer.GetByID(ctx, skewRateID)
	if after3.Status != "superseded" || after3.SupersededBy != res3.ReplacementID || after3.UpdatedAt <= futureAt {
		t.Fatalf("clock-skew Rate target = status:%s superseded_by:%q updated_at:%d (want > %d)",
			after3.Status, after3.SupersededBy, after3.UpdatedAt, futureAt)
	}

	// 4) Engine.Record(SupersedesID) when target's updated_at is ahead of local clock.
	skewRecID := "skew-record-target"
	skewRecWire := ToWireRecord(&Record{
		ID: skewRecID, Kind: KindLearning, Title: "skew record",
		Body: "enable legacy cache backend v1 for local development",
		CreatedAt: futureAt, UpdatedAt: futureAt, Status: "active", Confidence: 1.0,
	})
	if _, _, err := origin.SyncApply(ctx, skewRecWire); err != nil {
		t.Fatal(err)
	}
	if _, _, err := peer.SyncApply(ctx, skewRecWire); err != nil {
		t.Fatal(err)
	}
	repID4, _, _, err := origin.Record(ctx, NewMemory{
		Kind: KindLearning, Body: "enable modern cache backend v2 for local development", SupersedesID: skewRecID,
	})
	if err != nil {
		t.Fatal(err)
	}
	pending4, _ := origin.PendingPush(ctx)
	for _, item := range pending4 {
		if _, _, err := peer.SyncApply(ctx, item.Record); err != nil {
			t.Fatal(err)
		}
	}
	after4, _ := peer.GetByID(ctx, skewRecID)
	if after4.Status != "superseded" || after4.SupersededBy != repID4 || after4.UpdatedAt <= futureAt {
		t.Fatalf("clock-skew Record target = status:%s superseded_by:%q updated_at:%d (want > %d)",
			after4.Status, after4.SupersededBy, after4.UpdatedAt, futureAt)
	}
}
