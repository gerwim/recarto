package memory

import (
	"fmt"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

func TestCompactPreviewMatchesOneLogicalMerge(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(15000)))
	const body = "Always close the input stream after parsing the file"
	insertActive(t, e, KindLearning, body, 1)
	insertActive(t, e, KindLearning, body, 1)
	before := ledger.EstimateTokens(" "+body) * 2
	preview, err := e.Compact(ctx, CompactOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview.Deduped != 1 || preview.LiveTokensBefore != before || preview.LiveTokensAfter != before/2 {
		t.Errorf("wrong preview: %+v", preview)
	}
	if n, err := e.LiveTokens(ctx); err != nil || n != before {
		t.Fatalf("dry run wrote to store: tokens=%d, err=%v", n, err)
	}
	actual, err := e.Compact(ctx, CompactOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if preview != actual {
		t.Errorf("different results: preview=%+v applied=%+v", preview, actual)
	}
	if n, err := e.LiveTokens(ctx); err != nil || n != actual.LiveTokensAfter {
		t.Errorf("reported %d, actual %d, err=%v", actual.LiveTokensAfter, n, err)
	}
}

func TestCompactMergesBeforeEvictingUniqueKnowledge(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(2000)))
	a := insertActive(t, e, KindLearning, "Check the remote revision before committing state", 0)
	const body = "Keep the input stream open until the parser finishes"
	insertActive(t, e, KindLearning, body, 2)
	insertActive(t, e, KindLearning, body, 2)
	n, err := e.LiveTokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	opts := CompactOptions{Force: true, BudgetTokens: n - 1, DryRun: true}
	preview, err := e.Compact(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	opts.DryRun = false
	actual, err := e.Compact(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	if preview != actual || actual.Deduped != 1 || actual.Archived != 0 || statusOf(t, e, a) != "active" {
		t.Fatalf("unique row must survive: preview=%+v actual=%+v", preview, actual)
	}
}

func TestCompactPreservesPinsAnchorsAndFeedback(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1000)))
	const body = "Bind the worker lifetime to the request context"
	pinned := insertActive(t, e, KindLearning, body, 2)
	other := insertActive(t, e, KindLearning, body, 7)
	for _, q := range []struct {
		sql string
		id  string
	}{
		{`UPDATE memories SET pinned=1,recall_count=3,reinforcement_count=2,confidence=0.4 WHERE id=?`, pinned},
		{`UPDATE memories SET recall_count=4,reinforcement_count=6,confidence=0.9,updated_at=9000,last_verified_at=500 WHERE id=?`, other},
		{`INSERT INTO memory_refs VALUES(?,'file','worker.go','aaaaaaaaaaaaaaaa')`, pinned},
		{`INSERT INTO memory_refs VALUES(?,'file','worker.go','bbbbbbbbbbbbbbbb')`, other},
		{`INSERT INTO memory_refs VALUES(?,'symbol','RequestOrchestrator','cccccccccccccccc')`, other},
		{`INSERT INTO memory_votes VALUES(?,'alice','noisy','old verdict',50)`, pinned},
		{`INSERT INTO memory_votes VALUES(?,'alice','verified','validated',500)`, other},
		{`INSERT INTO memory_votes VALUES(?,'bob','incorrect','later correction',800)`, pinned},
	} {
		if _, err := e.st.DB.Exec(q.sql, q.id); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
	rep, err := e.Compact(ctx, CompactOptions{Force: true})
	if err != nil || rep.Deduped != 1 {
		t.Fatalf("compact: %+v %v", rep, err)
	}
	r, err := e.GetByID(ctx, pinned)
	if err != nil || r == nil || r.Status != "active" || !r.Pinned || statusOf(t, e, other) != "superseded" {
		t.Fatalf("lost pin: %+v err=%v", r, err)
	}
	checkMergeEvidence(t, r)
	var epoch int64
	if err := e.st.DB.QueryRow(`SELECT last_used_epoch FROM memories WHERE id=?`, pinned).Scan(&epoch); err != nil || epoch != 7 {
		t.Errorf("last use %d, %v", epoch, err)
	}
	hits, err := e.lex.Search(ctx, "RequestOrchestrator", KindLearning, 10)
	if err != nil || len(hits) != 1 || hits[0].ID != pinned {
		t.Errorf("missing lexical anchor: %+v, %v", hits, err)
	}
	pending, err := e.PendingPush(ctx)
	if err != nil || len(pending) != 1 || pending[0].Record.ID != pinned || len(pending[0].Record.Refs) != 2 || !pending[0].Record.Pinned {
		t.Errorf("incomplete sync: %+v, %v", pending, err)
	}
}

func checkMergeEvidence(t *testing.T, r *Record) {
	t.Helper()
	if len(r.Refs) != 2 || r.Refs[0].AnchorHash != "bbbbbbbbbbbbbbbb" || r.Refs[1].Value != "RequestOrchestrator" {
		t.Errorf("references: %+v", r.Refs)
	}
	if r.UpvoteCount != 1 || r.NoiseCount != 0 || r.DownvoteCount != 1 || len(r.Votes) != 2 || r.LastVerifiedAt != 500 || r.DisputedAt != 800 {
		t.Errorf("lost feedback: %+v", r)
	}
	if r.ReinforcementCount != 9 || r.Confidence != 0.9 || r.RecallCount != 7 || r.UpdatedAt <= 9000 {
		t.Errorf("lost activity or version: %+v", r)
	}
}

func TestFailedCompactKeepsEpochAndNotesIntact(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(6_000_000)))
	const body = "Do not advance the offset before accepting the next record"
	a := insertActive(t, e, KindLearning, body, 1)
	b := insertActive(t, e, KindLearning, body, 1)
	if _, err := e.st.DB.Exec(`CREATE TRIGGER reject_merge BEFORE UPDATE OF reinforcement_count ON memories
 BEGIN SELECT RAISE(FAIL,'interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Compact(ctx, CompactOptions{}); err == nil {
		t.Fatal("expected failure")
	}
	if statusOf(t, e, a) != "active" || statusOf(t, e, b) != "active" {
		t.Error("partial merge")
	}
	if epoch, err := e.Epoch(ctx); err != nil || epoch != 1 {
		t.Errorf("failed pass advanced epoch to %d: %v", epoch, err)
	}
	if _, err := e.st.DB.Exec(`DROP TRIGGER reject_merge`); err != nil {
		t.Fatal(err)
	}
	if rep, err := e.Compact(ctx, CompactOptions{}); err != nil || !rep.Ran || rep.Deduped != 1 {
		t.Fatalf("immediate retry: %+v, %v", rep, err)
	}
}

func BenchmarkCompactPreview(b *testing.B) {
	for _, duplicates := range []bool{false, true} {
		b.Run(fmt.Sprintf("duplicates=%t", duplicates), func(b *testing.B) {
			e := newAnchoredStore(b, 256)
			if !duplicates {
				if _, err := e.st.DB.Exec(`UPDATE memory_minhash SET hash=rowid`); err != nil {
					b.Fatal(err)
				}
			}
			for b.Loop() {
				if _, err := e.Compact(b.Context(), CompactOptions{DryRun: true}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestArchiveDoesNotInvalidateAnIneligibleNote(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1000)))
	a := insertActive(t, e, KindDecision, "transactional retention policy", 1)
	b := insertActive(t, e, KindLearning, "transactional retention hint", 1)
	if _, err := e.st.DB.Exec(`UPDATE memories SET pinned=1 WHERE id=?`, b); err != nil {
		t.Fatal(err)
	}
	if err := e.st.WriteTx(ctx, func(c store.Conn) error { return e.archiveRows(ctx, c, []string{a, b}, 5, 1000) }); err != nil {
		t.Fatal(err)
	}
	hits, err := e.lex.Search(ctx, "transactional", "", 10)
	if err != nil || len(hits) != 2 || statusOf(t, e, a) != "active" || statusOf(t, e, b) != "active" {
		t.Fatalf("lost protected note: %+v %v", hits, err)
	}
}

func TestCompactWaitsForPendingSync(t *testing.T) {
	ctx := t.Context()
	e := queuedNotes(t, 4)
	if _, err := e.st.DB.Exec(`UPDATE memories SET status='superseded' WHERE id='rule0000';
   UPDATE memories SET status='archived',archived_epoch=1 WHERE id='rule0001';
   INSERT INTO meta(key,value) VALUES ('compact_activity_epoch',100)
   ON CONFLICT(key) DO UPDATE SET value=100`); err != nil {
		t.Fatal(err)
	}
	opts := CompactOptions{Force: true, BudgetTokens: 1, SyncEnabled: true}
	rep, err := e.Compact(ctx, opts)
	if err != nil || rep.Deduped != 0 || rep.Archived != 0 || rep.SupersededGCd != 0 || rep.ArchiveGCd != 0 {
		t.Fatalf("queued records changed: %+v, %v", rep, err)
	}
	queued, err := e.PendingPush(ctx)
	if err != nil || len(queued) != 4 {
		t.Fatalf("expected 4 queued records, got %d: %v", len(queued), err)
	}
	var sent []IDVersion
	for _, item := range queued {
		sent = append(sent, IDVersion{ID: item.Record.ID, Version: item.Version})
	}
	if err := e.ClearPushed(ctx, sent); err != nil {
		t.Fatal(err)
	}
	opts.BudgetTokens = DefaultBudgetTokens
	rep, err = e.Compact(ctx, opts)
	if err != nil || rep.Deduped != 1 || rep.Archived != 0 || rep.SupersededGCd != 1 || rep.ArchiveGCd != 1 {
		t.Fatalf("did not collect after confirmation: %+v, %v", rep, err)
	}
}

func TestCompactCombinesDisputesAndRetargetsAliases(t *testing.T) {
	t.Setenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD", "2")
	ctx := t.Context()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(4000)))
	const body = "Load the migration script from the release directory"
	a := insertActive(t, e, KindLearning, body, 1)
	b := insertActive(t, e, KindLearning, body, 2)
	if a > b {
		a, b = b, a
	}
	for i, id := range []string{a, b} {
		if _, err := e.Rate(ctx, RateInput{ID: id, SessionID: fmt.Sprint(i), Verdict: VerdictOutdated, Reason: "old procedure"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := e.st.DB.Exec(`INSERT INTO memory_sync_merges(id,canonical_id,updated_at) VALUES('remote',?,3000)`, b); err != nil {
		t.Fatal(err)
	}
	preview, err := e.Compact(ctx, CompactOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	r, err := e.Compact(ctx, CompactOptions{Force: true})
	if err != nil || r != preview || r.Archived != 1 || r.Deduped != 1 || r.LiveTokensAfter != 0 {
		t.Fatalf("report %+v, preview %+v, %v", r, preview, err)
	}
	if rec, err := e.GetByID(ctx, a); err != nil || rec == nil || rec.Status != "archived" || !rec.DisputeArchived || rec.ActiveDisputeCount != 2 {
		t.Errorf("merged disputes: %+v, err=%v", rec, err)
	}
	if id, at, ok, err := e.getSyncMerge(ctx, e.st.DB, "remote"); err != nil || !ok || id != a || at != 3000 {
		t.Errorf("alias lost: %q, %d, %t, %v", id, at, ok, err)
	}
	if hits, err := e.lex.Search(ctx, "migration", "", 10); err != nil || len(hits) != 0 {
		t.Errorf("archived note visible: %v, %v", hits, err)
	}
}

func TestCompactRequiresDirectMatchToCanonical(t *testing.T) {
	member := func(id, body string) *dedupMember {
		return &dedupMember{row: &candidate{id: id, kind: KindLearning}, claim: claim{body: body}, bands: []int{1, 2}}
	}
	a := member("a", "alpha bravo charlie delta echo foxtrot golf hotel india juliet")
	b := member("b", "alpha bravo charlie delta echo foxtrot golf hotel india juliet kilo lima mike")
	c := member("c", "delta echo foxtrot golf hotel india juliet kilo lima mike")
	if a.similarity(b) == 0 || b.similarity(c) == 0 || a.similarity(c) > 0 {
		t.Fatal("bad similarity fixture")
	}
	merges, err := clusterMembers(t.Context(), []*dedupMember{c, b, a})
	if err != nil || len(merges) != 1 || merges[0].canonical != a.row || len(merges[0].duplicates) != 1 || merges[0].duplicates[0] != b.row {
		t.Fatalf("expected a ← b, c separate: %+v, %v", merges, err)
	}
}
