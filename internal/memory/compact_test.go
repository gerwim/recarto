package memory

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

func TestEpochDefaultsToOne(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	got, err := e.Epoch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got != 1 {
		t.Errorf("fresh-store epoch = %d, want 1", got)
	}
}

func TestRelevanceDecaysWithAge(t *testing.T) {
	fresh := relevance(KindLearning, 0, 0, 1.0)
	stale := relevance(KindLearning, 60, 0, 1.0)
	if !(fresh > stale) {
		t.Errorf("relevance should decay with age: fresh=%v stale=%v", fresh, stale)
	}
}

func TestEvictableKinds(t *testing.T) {
	for _, k := range []Kind{KindPreference, KindLearning, KindTodo} {
		if !evictable(k) {
			t.Errorf("%s should be evictable", k)
		}
	}
	for _, k := range []Kind{KindDecision, KindBug, KindDoNotRepeat} {
		if evictable(k) {
			t.Errorf("%s must be exempt from eviction", k)
		}
	}
}

func TestGCSupersededDeletesRows(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(13_000_000)))
	ctx := context.Background()
	oldID, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision,
		Body: "we will store markdown files committed in the repo"})
	if err != nil {
		t.Fatal(err)
	}
	// A distinct-body superseding record marks oldID superseded.
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision,
		Body:         "markdown is on-demand export only, sqlite is source of truth",
		SupersedesID: oldID}); err != nil {
		t.Fatal(err)
	}

	n, err := gcSupersededTest(ctx, e, false)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("gc'd %d superseded rows, want 1", n)
	}
	var remaining int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories WHERE status='superseded'`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Errorf("%d superseded rows remain after GC", remaining)
	}
	// The superseding (active) row survives.
	var active int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories WHERE status='active'`).Scan(&active); err != nil {
		t.Fatal(err)
	}
	if active != 1 {
		t.Errorf("active rows = %d, want 1", active)
	}
}

func TestGCSupersededDryRunCounts(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(13_500_000)))
	ctx := context.Background()
	oldID, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision, Body: "old fact about the thing"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision, Body: "totally new and different statement", SupersedesID: oldID}); err != nil {
		t.Fatal(err)
	}

	n, err := gcSupersededTest(ctx, e, true) // dry-run
	if err != nil || n != 1 {
		t.Fatalf("dry-run count = %d (err %v), want 1", n, err)
	}
	var remaining int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories WHERE status='superseded'`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 1 {
		t.Errorf("dry-run must not delete; remaining superseded = %d, want 1", remaining)
	}
}

// insertActive inserts an active memory directly (bypassing Record's dedup so
// the test controls the row set), then sets its last_used_epoch. ids.New()
// guarantees a unique id even for identical bodies.
func insertActive(t *testing.T, e *Engine, kind Kind, body string, lastUsedEpoch int64) string {
	t.Helper()
	ctx := context.Background()
	id := ids.New()
	nm := NewMemory{Kind: kind, Body: body}
	st := nm.searchText()
	set := shingleSet(nm.Body)
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		if err := e.insert(ctx, c, id, nm, st, simHash64(set), bandHashes(minHashSignature(set)), 1, nil); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `UPDATE memories SET last_used_epoch=? WHERE id=?`, lastUsedEpoch, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func statusOf(t *testing.T, e *Engine, id string) string {
	t.Helper()
	var s string
	if err := e.st.DB.QueryRowContext(context.Background(),
		`SELECT status FROM memories WHERE id=?`, id).Scan(&s); err != nil {
		t.Fatal(err)
	}
	return s
}

func TestEvictQuietRepoInvariant(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(14_000_000)))
	ctx := context.Background()
	id := insertActive(t, e, KindLearning, "a small but still-true fact", 1)
	// Epoch advanced far into the future, but the store is tiny.
	archived, _, _, err := evictTest(ctx, e, 100000, DefaultBudgetTokens, false)
	if err != nil {
		t.Fatal(err)
	}
	if archived != 0 {
		t.Errorf("quiet repo under budget archived %d rows, want 0", archived)
	}
	if statusOf(t, e, id) != "active" {
		t.Error("memory was archived despite the store being far under budget")
	}
}

func TestEvictArchivesLowestScoredFirst(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(14_100_000)))
	ctx := context.Background()
	body := "this body is sized so three of them exceed the test budget xxxx"
	stale := insertActive(t, e, KindLearning, body+" one", 1)    // age 99 -> lowest relevance
	mid := insertActive(t, e, KindLearning, body+" two", 90)     // age 10
	fresh := insertActive(t, e, KindLearning, body+" three", 95) // age 5
	rowTok := ledger.EstimateTokens(body + " one")               // each row ~ same size
	budget := 2*rowTok + 1                                       // fits exactly two rows

	archived, before, after, err := evictTest(ctx, e, 100, budget, false)
	if err != nil {
		t.Fatal(err)
	}
	if archived != 1 {
		t.Fatalf("archived %d, want 1 (before=%d after=%d budget=%d)", archived, before, after, budget)
	}
	if statusOf(t, e, stale) != "archived" {
		t.Error("the stalest (lowest-relevance) memory should be archived first")
	}
	if statusOf(t, e, mid) != "active" || statusOf(t, e, fresh) != "active" {
		t.Error("higher-relevance memories must be kept")
	}
}

func TestEvictExemptKindsNeverArchived(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(14_200_000)))
	ctx := context.Background()
	dec := insertActive(t, e, KindDecision, "a durable architectural decision record", 1)
	bug := insertActive(t, e, KindBug, "a fix we never want to lose from history", 1)
	// Force eviction pressure with a tiny budget.
	if _, _, _, err := evictTest(ctx, e, 100, 1, false); err != nil {
		t.Fatal(err)
	}
	if statusOf(t, e, dec) != "active" || statusOf(t, e, bug) != "active" {
		t.Error("decision/bug must be exempt from eviction even under budget pressure")
	}
}

func TestEvictSkipsPinned(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(14_250_000)))
	ctx := context.Background()
	// `learning` is normally evictable, but pinning a still-valid one must exempt it
	// from decay-eviction even under hard budget pressure — record_memory advertises
	// pinned as "pin so it is never evicted".
	pinned := insertActive(t, e, KindLearning, "a still-valid learning the user pinned to keep forever", 1)
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		_, err := c.ExecContext(ctx, `UPDATE memories SET pinned=1 WHERE id=?`, pinned)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	unpinned := insertActive(t, e, KindLearning, "an unpinned learning that may be evicted away", 1)

	// Tiny budget => eviction pressure on both rows.
	if _, _, _, err := evictTest(ctx, e, 100, 1, false); err != nil {
		t.Fatal(err)
	}
	if statusOf(t, e, pinned) != "active" {
		t.Error("a pinned memory must be exempt from decay-eviction even under budget pressure")
	}
	if statusOf(t, e, unpinned) != "archived" {
		t.Error("the unpinned evictable memory should still be archived under budget pressure")
	}
}

func TestEvictRemovesFromFTS(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(14_300_000)))
	ctx := context.Background()
	insertActive(t, e, KindLearning, "uniquetoken about archival removal from index", 1)
	if _, _, _, err := evictTest(ctx, e, 100, 1, false); err != nil {
		t.Fatal(err)
	}
	res, err := e.lex.Search(ctx, "uniquetoken", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 0 {
		t.Errorf("archived memory still in FTS index: %d hits", len(res))
	}
}

func TestEvictDryRunDoesNotArchive(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(14_400_000)))
	ctx := context.Background()
	id := insertActive(t, e, KindLearning, "an evictable learning under dry-run pressure", 1)
	// Tiny budget => the row WOULD be archived, but dry-run must not write.
	archived, _, _, err := evictTest(ctx, e, 100, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	if archived != 1 {
		t.Errorf("dry-run plan archived = %d, want 1", archived)
	}
	if statusOf(t, e, id) != "active" {
		t.Error("dry-run must not actually archive the row")
	}
}

func TestDedupSweepMergesNearDuplicates(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(15_000_000)))
	ctx := context.Background()
	// Two IDENTICAL-body same-kind rows inserted directly (Record would have
	// deduped them at write time). They share all MinHash bands -> collide.
	a := insertActive(t, e, KindLearning, "set busy timeout so writers wait instead of erroring", 5)
	b := insertActive(t, e, KindLearning, "set busy timeout so writers wait instead of erroring", 5)

	merged, err := sweepTest(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if merged != 1 {
		t.Fatalf("merged %d, want 1", merged)
	}
	// Exactly one of {a,b} is now superseded; the other is the active canonical
	// with a bumped reinforcement_count.
	sa, sb := statusOf(t, e, a), statusOf(t, e, b)
	if (sa == "superseded") == (sb == "superseded") {
		t.Fatalf("expected exactly one superseded; got a=%s b=%s", sa, sb)
	}
	var rc int
	if err := e.st.DB.QueryRowContext(ctx,
		`SELECT reinforcement_count FROM memories WHERE status='active'`).Scan(&rc); err != nil {
		t.Fatal(err)
	}
	if rc < 1 {
		t.Errorf("canonical reinforcement_count = %d, want >= 1", rc)
	}
}

func TestDedupSweepRespectsKind(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(15_100_000)))
	ctx := context.Background()
	a := insertActive(t, e, KindLearning, "identical body across two different kinds here", 5)
	b := insertActive(t, e, KindPreference, "identical body across two different kinds here", 5)

	merged, err := sweepTest(ctx, e)
	if err != nil {
		t.Fatal(err)
	}
	if merged != 0 {
		t.Errorf("merged %d across kinds, want 0", merged)
	}
	if statusOf(t, e, a) != "active" || statusOf(t, e, b) != "active" {
		t.Error("rows of different kinds must not be merged")
	}
}

func TestCompactAdvancesEpochWhenForced(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	ctx := context.Background()
	rep, err := e.Compact(ctx, CompactOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Ran || rep.Epoch != 2 { // fresh epoch is 1; one pass -> 2
		t.Fatalf("ran=%v epoch=%d, want ran=true epoch=2", rep.Ran, rep.Epoch)
	}
}

func TestCompactSkipsWithinInterval(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	ctx := context.Background()
	first, err := e.Compact(ctx, CompactOptions{}) // first run sets last_run
	if err != nil {
		t.Fatal(err)
	}
	if !first.Ran {
		t.Fatal("first compaction on a fresh store should run (gate not yet set)")
	}
	rep, err := e.Compact(ctx, CompactOptions{}) // immediately again: gated
	if err != nil {
		t.Fatal(err)
	}
	if rep.Ran {
		t.Error("second compaction within minInterval should be skipped")
	}
	// --force overrides the gate.
	rep, err = e.Compact(ctx, CompactOptions{Force: true})
	if err != nil || !rep.Ran {
		t.Fatalf("forced compaction should run; ran=%v err=%v", rep.Ran, err)
	}
}

func TestCompactDryRunDoesNotWrite(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	ctx := context.Background()
	// Seed a superseded row.
	oldID, _, _, _ := e.Record(ctx, NewMemory{Kind: KindDecision, Body: "old decision text here"})
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision, Body: "a wholly different decision now", SupersedesID: oldID}); err != nil {
		t.Fatal(err)
	}

	before, _ := e.Epoch(ctx)
	rep, err := e.Compact(ctx, CompactOptions{Force: true, DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if rep.SupersededGCd != 1 {
		t.Errorf("dry-run report SupersededGCd = %d, want 1", rep.SupersededGCd)
	}
	after, _ := e.Epoch(ctx)
	if after != before {
		t.Errorf("dry-run advanced the epoch %d -> %d", before, after)
	}
	var superseded int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories WHERE status='superseded'`).Scan(&superseded); err != nil {
		t.Fatal(err)
	}
	if superseded != 1 {
		t.Error("dry-run must not delete superseded rows")
	}
}

func TestArchiveGCRespectsGrace(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(16_000_000)))
	ctx := context.Background()
	id := insertActive(t, e, KindLearning, "a memory archived long ago in epoch terms", 1)
	// Archive it at epoch 1.
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		return e.archiveRows(ctx, c, []string{id}, 1, 16_000_000)
	}); err != nil {
		t.Fatal(err)
	}

	// At epoch within grace: not collected.
	n, err := gcArchivedTest(ctx, e, 1+archiveGraceEpochs-1)
	if err != nil || n != 0 {
		t.Fatalf("within grace gc'd %d (err %v), want 0", n, err)
	}
	// At the exact grace boundary (delta == archiveGraceEpochs): the strict `>`
	// means the row survives. This pins the boundary semantics.
	n, err = gcArchivedTest(ctx, e, 1+archiveGraceEpochs)
	if err != nil || n != 0 {
		t.Fatalf("at grace boundary gc'd %d (err %v), want 0", n, err)
	}
	// At epoch past grace: collected.
	n, err = gcArchivedTest(ctx, e, 1+archiveGraceEpochs+1)
	if err != nil || n != 1 {
		t.Fatalf("past grace gc'd %d (err %v), want 1", n, err)
	}
	var total int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memories WHERE id=?`, id).Scan(&total); err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Error("archived row past grace should be hard-deleted")
	}
}

func TestTodoIsEvictable(t *testing.T) {
	if !evictable(KindTodo) {
		t.Error("todo should be evictable so untouched todos decay")
	}
	if got := halfLifeEpochs(KindTodo); got != halfLifeStdEpochs {
		t.Errorf("todo half-life = %v, want standard %v", got, halfLifeStdEpochs)
	}
}

func TestCompactSingleFlightIsConsistent(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	ctx := context.Background()

	const goroutines = 8
	var wg sync.WaitGroup
	var mu sync.Mutex
	ran := 0
	for i := 0; i < goroutines; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep, err := e.Compact(ctx, CompactOptions{Force: true})
			if err != nil {
				t.Errorf("compact: %v", err)
				return
			}
			if rep.Ran {
				mu.Lock()
				ran++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	// Invariant: the epoch advances exactly once per pass that actually ran.
	epoch, err := e.Epoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if epoch != int64(1+ran) { // fresh epoch 1 + one bump per ran pass
		t.Errorf("epoch = %d, want %d (1 + ran=%d)", epoch, 1+ran, ran)
	}
	if ran < 1 {
		t.Error("at least one concurrent pass should have run")
	}
	var integrity string
	if err := e.st.DB.QueryRowContext(ctx, `PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatal(err)
	}
	if integrity != "ok" {
		t.Errorf("integrity_check = %q", integrity)
	}
}

func TestStampRecalledPassiveAndNoisyHygiene(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.UnixMilli(10_000_000))
	e := newTestEngine(t, clk)

	// Advance epoch to 5.
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		return setMetaInt(ctx, c, metaActivityEpoch, 5)
	}); err != nil {
		t.Fatal(err)
	}

	noisyID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "noisy item", Body: "unique_noisy_stamp_token", Author: "t", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	cleanID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "clean item", Body: "unique_clean_stamp_token", Author: "t", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{ID: noisyID, SessionID: "s1", Verdict: VerdictNoisy}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{ID: noisyID, SessionID: "s2", Verdict: VerdictNoisy}); err != nil {
		t.Fatal(err)
	}

	// Baseline recall (SessionStart) does not refresh last_used_epoch for either.
	if err := e.NoteDisplayed(ctx, SessionDisplay, fullDisplays([]RecallResult{
		{Record: &Record{ID: noisyID}},
		{Record: &Record{ID: cleanID}},
	})); err != nil {
		t.Fatal(err)
	}
	// Non-baseline recall refreshes cleanID, but NOT unverified noisyID.
	if err := e.NoteDisplayed(ctx, LookupDisplay, fullDisplays([]RecallResult{
		{Record: &Record{ID: noisyID}},
		{Record: &Record{ID: cleanID}},
	})); err != nil {
		t.Fatal(err)
	}

	var noisyEpoch, cleanEpoch int64
	var noisyCount, cleanCount int
	if err := e.st.DB.QueryRow(`SELECT last_used_epoch, recall_count FROM memories WHERE id = ?`, noisyID).Scan(&noisyEpoch, &noisyCount); err != nil {
		t.Fatal(err)
	}
	if err := e.st.DB.QueryRow(`SELECT last_used_epoch, recall_count FROM memories WHERE id = ?`, cleanID).Scan(&cleanEpoch, &cleanCount); err != nil {
		t.Fatal(err)
	}
	if noisyEpoch != 0 || noisyCount != 2 {
		t.Fatalf("noisy: epoch=%d count=%d, want 0/2", noisyEpoch, noisyCount)
	}
	if cleanEpoch != 5 || cleanCount != 2 {
		t.Fatalf("clean: epoch=%d count=%d, want 5/2", cleanEpoch, cleanCount)
	}
}

func TestPassiveDisplaysLeaveRankingAndEvictionUnchanged(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	add := func(body string, confidence float64) string {
		t.Helper()
		id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Body: body})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.DB.Exec(`UPDATE memories SET confidence=? WHERE id=?`, confidence, id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	shown := add("SQLite checkpoint scheduling avoids writer starvation", 1)
	other := add("Formatting Markdown tables with aligned pipes", 0.75)
	read := func() RecallResult {
		t.Helper()
		rs, err := e.Ranked(ctx, RecallQuery{TaskHint: "SQLite checkpoint", LexicalOnly: true})
		if err != nil || len(rs) != 1 || rs[0].Record.ID != shown {
			t.Fatalf("ranking: %+v, %v", rs, err)
		}
		return rs[0]
	}
	initial := read()
	for range 25 {
		if err := e.NoteDisplayed(ctx, SessionDisplay, fullDisplays([]RecallResult{initial})); err != nil {
			t.Fatal(err)
		}
	}
	current := read()
	if current.Record.RecallCount != 25 || current.Score != initial.Score {
		t.Errorf("count %d, score %g, want 25 and %g", current.Record.RecallCount, current.Score, initial.Score)
	}
	live, err := e.LiveTokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if n, _, _, err := evictTest(ctx, e, 1, live-1, false); err != nil || n != 1 {
		t.Fatalf("evicted %d, want one: %v", n, err)
	}
	if r, err := e.GetByID(ctx, other); err != nil || r.Status != "archived" {
		t.Errorf("expected lower-confidence item to be archived: %+v, %v", r, err)
	}
}

func TestEvictToBudgetPenalizesExplicitNoise(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.UnixMilli(10_000_000))
	e := newTestEngine(t, clk)

	// Under budget -> evicts nothing.
	verID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "verified", Body: "sqlite wal checkpoint keeps readers unblocked across concurrent transactions", Author: "t", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	noisyID, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "noisy", Body: "always format markdown tables with aligned pipes in documentation", Author: "t", Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{ID: verID, SessionID: "s1", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{ID: noisyID, SessionID: "s1", Verdict: VerdictNoisy}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{ID: noisyID, SessionID: "s2", Verdict: VerdictNoisy}); err != nil {
		t.Fatal(err)
	}

	// Under large budget: evicts nothing.
	archived, _, _, err := evictTest(ctx, e, 1, 10000, false)
	if err != nil || archived != 0 {
		t.Fatalf("under budget archived=%d err=%v, want 0", archived, err)
	}

	// Over budget (budget = live - 1 -> room for 1 of the 2): noisy must be evicted before verified.
	live, err := e.LiveTokens(ctx)
	if err != nil {
		t.Fatal(err)
	}
	archived, _, _, err = evictTest(ctx, e, 1, live-1, false)
	if err != nil || archived != 1 {
		t.Fatalf("over budget archived=%d err=%v, want 1", archived, err)
	}
	verRec, _ := e.GetByID(ctx, verID)
	noisyRec, _ := e.GetByID(ctx, noisyID)
	if verRec.Status != "active" || noisyRec.Status != "archived" {
		t.Fatalf("ver=%s noisy=%s, want active/archived", verRec.Status, noisyRec.Status)
	}
}

func TestLiveTokensMatchesRecallForNonASCIIContent(t *testing.T) {
	e := newTestEngine(t, clock.Real{})
	ctx := t.Context()
	var want int
	for i, rec := range []Record{{Title: "日本語", Body: "reporting \x00 problems 🙂"}, {Body: "Résumé du rapport"}, {}} {
		if _, err := e.st.DB.Exec(`INSERT INTO memories(id,title,kind,body,created_at,updated_at)
       VALUES(?,?,'learning',?,1,1)`, i, rec.Title, rec.Body); err != nil {
			t.Fatal(err)
		}
		expected := ledger.EstimateTokens(rec.Title + " " + rec.Body)
		if rec.estimatedTokens() != expected {
			t.Fatalf("bytes %d, text %d", rec.estimatedTokens(), expected)
		}
		want += expected
	}
	if n, err := e.LiveTokens(ctx); err != nil || n != want {
		t.Fatalf("got %d tokens, want %d: %v", n, want, err)
	}
}

func sweepTest(ctx context.Context, e *Engine) (int, error) {
	r, err := e.Compact(ctx, CompactOptions{Force: true})
	return r.Deduped, err
}

func gcSupersededTest(ctx context.Context, e *Engine, dry bool) (int, error) {
	r, err := e.Compact(ctx, CompactOptions{Force: true, DryRun: dry})
	return r.SupersededGCd, err
}

// Exercise one budget step in isolation. Some fixtures intentionally use
// similar bodies so that every row has the same token cost.
func evictTest(ctx context.Context, e *Engine, epoch int64, budget int, dry bool) (archived, before, after int, err error) {
	now := e.clk.Now().UnixMilli()
	run := e.st.WriteTx
	if dry {
		run = e.st.ReadTx
	}
	err = run(ctx, func(c store.Conn) error {
		active, err := loadActive(ctx, c, false)
		if err != nil {
			return err
		}
		before = active.tokens()
		ids, n := active.evictions(epoch, now, budget)
		archived, after = len(ids), n
		if dry {
			return nil
		}
		return e.archiveRows(ctx, c, ids, epoch, now)
	})
	return
}

func gcArchivedTest(ctx context.Context, e *Engine, epoch int64) (int, error) {
	n := 0
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		old, err := collectGarbage(ctx, c, epoch, false)
		if err != nil {
			return err
		}
		n = len(old.archived)
		return e.deleteMemoryRows(ctx, c, old.archived)
	})
	return n, err
}
