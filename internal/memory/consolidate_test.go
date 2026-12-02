package memory

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/syncwire"
)

type fakeAnchorResolver struct {
	hashes map[string]string
}

func (f fakeAnchorResolver) Dangling(_ context.Context, _ string, _ []Ref) ([]Ref, error) {
	return nil, nil
}

func (f fakeAnchorResolver) ResolveRefs(_ context.Context, _ string, refs []Ref) ([]ResolvedRef, bool, error) {
	out := make([]ResolvedRef, len(refs))
	for i, r := range refs {
		h := f.hashes[string(r.Type)+":"+r.Value]
		out[i] = ResolvedRef{Ref: r, Present: true, Hash: h}
	}
	return out, true, nil
}

func TestConsolidateManyToOneAtomicAndNearDupExcluded(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(1_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	idA, _, _, err := e.Record(ctx, NewMemory{
		Kind:   KindLearning,
		Title:  "SQLite WAL busy timeout",
		Body:   "SQLite WAL mode requires setting busy_timeout to 5000ms so concurrent writers wait instead of failing immediately with SQLITE_BUSY",
		Branch: "main",
		Source: "mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	idB, _, _, err := e.Record(ctx, NewMemory{
		Kind:   KindLearning,
		Title:  "SQLite write contention",
		Body:   "Always configure PRAGMA synchronous NORMAL alongside WAL journal mode for balanced durability and throughput in local stores",
		Branch: "main",
		Source: "mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	idC, _, _, err := e.Record(ctx, NewMemory{
		Kind:   KindLearning,
		Title:  "Unrelated HTTP client timeout",
		Body:   "HTTP sync client uses a 30s request timeout for batch uploads",
		Branch: "main",
		Source: "mcp",
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	// Consolidated body has Jaccard >= 0.55 with idA; near-dup exclusion must
	// prevent reinforcing idA and instead insert D while superseding A and B.
	res, err := e.RecordWithResult(ctx, NewMemory{
		Kind:          KindLearning,
		Title:         "SQLite WAL configuration",
		Body:          "SQLite WAL mode requires setting busy_timeout to 5000ms so concurrent writers wait instead of failing immediately with SQLITE_BUSY",
		Branch:        "main",
		Source:        "mcp",
		SupersedesIDs: []string{idA, idB},
		InheritRefs:   true,
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if res.Reinforced {
		t.Fatal("expected new consolidated memory, got Reinforced=true")
	}
	if len(res.SupersededIDs) != 2 || res.SupersededIDs[0] != idA || res.SupersededIDs[1] != idB {
		t.Fatalf("SupersededIDs = %v, want [%s %s]", res.SupersededIDs, idA, idB)
	}

	recD, err := e.GetByID(ctx, res.ID)
	if err != nil || recD == nil {
		t.Fatalf("GetByID(D) = %v, %v", recD, err)
	}
	if recD.Status != "active" || recD.SupersedesID != idA {
		t.Fatalf("D status=%q supersedes_id=%q, want active / %s", recD.Status, recD.SupersedesID, idA)
	}

	for _, tid := range []string{idA, idB} {
		rec, err := e.GetByID(ctx, tid)
		if err != nil || rec == nil {
			t.Fatalf("GetByID(%s) = %v, %v", tid, rec, err)
		}
		if rec.Status != "superseded" || rec.SupersededBy != res.ID {
			t.Fatalf("%s status=%q superseded_by=%q, want superseded / %s", tid, rec.Status, rec.SupersededBy, res.ID)
		}
	}
	recC, _ := e.GetByID(ctx, idC)
	if recC.Status != "active" {
		t.Fatalf("C status = %q, want active", recC.Status)
	}

	// Superseded targets must be removed from lexical recall.
	recalled, err := e.Recall(ctx, RecallQuery{
		TaskHint:    "SQLite WAL busy_timeout synchronous NORMAL",
		Branch:      "main",
		LexicalOnly: true,
		Limit:       10,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range recalled.Results {
		if r.Record.ID == idA || r.Record.ID == idB {
			t.Fatalf("superseded memory %s still returned by lexical recall", r.Record.ID)
		}
	}

	// All affected rows {D, A, B} must be queued in sync outbox.
	pending, err := e.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	queued := make(map[string]bool, len(pending))
	for _, p := range pending {
		queued[p.Record.ID] = true
	}
	for _, want := range []string{res.ID, idA, idB} {
		if !queued[want] {
			t.Fatalf("PendingPush missing %s; got %v", want, queued)
		}
	}
}

func TestConsolidateMetadataPreservation(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(2_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	e.SetRefResolver(fakeAnchorResolver{hashes: map[string]string{
		"file:a.go":  "oldhashA",
		"file:b.go":  "oldhashB",
		"symbol:Foo": "oldsymFoo",
	}})

	idA, _, _, err := e.Record(ctx, NewMemory{
		Kind:     KindDecision,
		Title:    "Decision A",
		Body:     "First architectural decision about component alpha",
		Refs:     []Ref{{Type: RefFile, Value: "a.go"}, {Type: RefTag, Value: "arch"}},
		Branch:   "main",
		Worktree: "/wt",
		Pinned:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	idB, _, _, err := e.Record(ctx, NewMemory{
		Kind:     KindDecision,
		Title:    "Decision B",
		Body:     "Second architectural decision about component beta",
		Refs:     []Ref{{Type: RefFile, Value: "b.go"}, {Type: RefSymbol, Value: "Foo"}, {Type: RefTag, Value: "arch"}},
		Branch:   "main",
		Worktree: "/wt",
		Pinned:   false,
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	// Votes on A: s1@t1 verified, s2@t3 verified, s3@t4 outdated
	// Votes on B: s2@t5 verified, s4@t2 verified, s5@t6 noisy
	var tS1, tS2B, tS4 int64
	rateStep := func(in RateInput) int64 {
		clk.Advance(time.Millisecond)
		if _, err := e.Rate(ctx, in); err != nil {
			t.Fatal(err)
		}
		return clk.Now().UnixMilli()
	}
	tS1 = rateStep(RateInput{ID: idA, SessionID: "s1", Verdict: VerdictVerified})
	tS4 = rateStep(RateInput{ID: idB, SessionID: "s4", Verdict: VerdictVerified})
	_ = rateStep(RateInput{ID: idA, SessionID: "s2", Verdict: VerdictVerified})
	_ = rateStep(RateInput{ID: idA, SessionID: "s3", Verdict: VerdictOutdated, Reason: "stale"})
	tS2B = rateStep(RateInput{ID: idB, SessionID: "s2", Verdict: VerdictVerified})
	_ = rateStep(RateInput{ID: idB, SessionID: "s5", Verdict: VerdictNoisy, Reason: "too verbose"})
	clk.Advance(time.Second)

	// Update resolver hashes so consolidation snapshots fresh anchor hashes.
	e.SetRefResolver(fakeAnchorResolver{hashes: map[string]string{
		"file:a.go":  "newhashA",
		"file:b.go":  "newhashB",
		"symbol:Foo": "newsymFoo",
	}})

	res, err := e.RecordWithResult(ctx, NewMemory{
		Kind:          KindDecision,
		Title:         "Consolidated Decision",
		Body:          "Unified architectural decision covering alpha and beta",
		Branch:        "main",
		Worktree:      "/wt",
		Pinned:        false, // must inherit true from idA
		SupersedesIDs: []string{idA, idB},
		InheritRefs:   true,
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	rec, err := e.GetByID(ctx, res.ID)
	if err != nil || rec == nil {
		t.Fatalf("GetByID = %v, %v", rec, err)
	}
	if !rec.Pinned {
		t.Fatal("expected Pinned=true inherited from idA")
	}
	if rec.UpvoteCount != 3 || rec.LastVerifiedAt != tS2B || rec.NoiseCount != 0 || rec.DownvoteCount != 0 || rec.ActiveDisputeCount != 0 {
		t.Fatalf("unexpected feedback counts: up=%d last=%d (want %d) noise=%d down=%d disputes=%d",
			rec.UpvoteCount, rec.LastVerifiedAt, tS2B, rec.NoiseCount, rec.DownvoteCount, rec.ActiveDisputeCount)
	}
	if len(rec.Votes) != 3 {
		t.Fatalf("expected 3 carried verified votes, got %d: %+v", len(rec.Votes), rec.Votes)
	}
	voteBySess := map[string]SessionVote{}
	for _, sv := range rec.Votes {
		voteBySess[sv.SessionID] = sv
	}
	if voteBySess["s1"].At != tS1 || voteBySess["s2"].At != tS2B || voteBySess["s4"].At != tS4 {
		t.Fatalf("unexpected carried votes: %+v", voteBySess)
	}

	gotRefs := map[string]string{}
	for _, r := range rec.Refs {
		gotRefs[string(r.Type)+":"+r.Value] = r.AnchorHash
	}
	if len(gotRefs) != 4 {
		t.Fatalf("expected 4 unioned refs, got %+v", rec.Refs)
	}
	if gotRefs["file:a.go"] != "newhashA" || gotRefs["file:b.go"] != "newhashB" || gotRefs["symbol:Foo"] != "newsymFoo" {
		t.Fatalf("expected fresh anchor hashes, got %+v", gotRefs)
	}
}

func TestConsolidateExplicitRefsAndRateReplacement(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(2_500_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	idA, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindDecision, Title: "A", Body: "Decision A with inherited ref",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)

	// Explicit refs disable inheritance.
	resExplicit, err := e.RecordWithResult(ctx, NewMemory{
		Kind:          KindDecision,
		Title:         "Explicit Ref Decision",
		Body:          "Replacing consolidated decision with explicit ref only",
		Refs:          []Ref{{Type: RefFile, Value: "only.go"}},
		Branch:        "main",
		SupersedesIDs: []string{idA},
		InheritRefs:   false,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	recExplicit, _ := e.GetByID(ctx, resExplicit.ID)
	if len(recExplicit.Refs) != 1 || recExplicit.Refs[0].Value != "only.go" {
		t.Fatalf("expected only explicit ref, got %+v", recExplicit.Refs)
	}

	// Stage 1 invariant: rate_memory replacement starts with zero inherited votes.
	idRated, _, _, err := e.Record(ctx, NewMemory{
		Kind:   KindLearning,
		Title:  "Outdated fact",
		Body:   "Old fact that was once verified",
		Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	if _, err := e.Rate(ctx, RateInput{ID: idRated, SessionID: "s1", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	clk.Advance(time.Second)
	rateRes, err := e.Rate(ctx, RateInput{
		ID:        idRated,
		SessionID: "s2",
		Verdict:   VerdictOutdated,
		Reason:    "changed",
		Replacement: &RateReplacement{
			Title:  "Updated fact",
			Body:   "New fact replacing the outdated one",
			Branch: "main",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	repRec, _ := e.GetByID(ctx, rateRes.ReplacementID)
	if repRec.UpvoteCount != 0 || len(repRec.Votes) != 0 {
		t.Fatalf("rate_memory replacement should have 0 votes, got up=%d votes=%+v", repRec.UpvoteCount, repRec.Votes)
	}
}

func applySyncRecords(t *testing.T, ctx context.Context, peer *Engine, recs ...syncwire.Record) {
	t.Helper()
	for _, rec := range recs {
		if _, _, err := peer.SyncApply(ctx, rec); err != nil {
			t.Fatal(err)
		}
	}
}

func assertPeerConverged(t *testing.T, ctx context.Context, name string, peer *Engine, idD, idA, idB string) {
	t.Helper()
	d, _ := peer.GetByID(ctx, idD)
	a, _ := peer.GetByID(ctx, idA)
	b, _ := peer.GetByID(ctx, idB)
	if d == nil || d.Status != "active" || !d.Pinned || d.UpvoteCount != 3 || len(d.Refs) != 2 {
		t.Fatalf("%s D = %+v, want active pinned upvote=3 refs=2", name, d)
	}
	if a == nil || a.Status != "superseded" || a.SupersededBy != idD {
		t.Fatalf("%s A = %+v, want superseded by %s", name, a, idD)
	}
	if b == nil || b.Status != "superseded" || b.SupersededBy != idD {
		t.Fatalf("%s B = %+v, want superseded by %s", name, b, idD)
	}
}

func TestConsolidateSyncConvergence(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(3_000_000))
	origin := newTestEngine(t, clk)
	peer1 := newTestEngine(t, clk)
	peer2 := newTestEngine(t, clk)
	ctx := context.Background()

	idA, _, _, err := origin.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "A", Body: "Alpha memory content for sync convergence", Refs: []Ref{{Type: RefFile, Value: "a.go"}}, Pinned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	idB, _, _, err := origin.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "B", Body: "Beta memory content for sync convergence", Refs: []Ref{{Type: RefFile, Value: "b.go"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []RateInput{
		{ID: idA, SessionID: "s1", Verdict: VerdictVerified},
		{ID: idB, SessionID: "s2", Verdict: VerdictVerified},
		{ID: idB, SessionID: "s3", Verdict: VerdictVerified},
	} {
		clk.Advance(time.Millisecond)
		if _, err := origin.Rate(ctx, v); err != nil {
			t.Fatal(err)
		}
	}

	// Seed peers with initial A and B before consolidation.
	initial, err := origin.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var initVers []IDVersion
	for _, item := range initial {
		initVers = append(initVers, IDVersion{ID: item.Record.ID, Version: item.Version})
		applySyncRecords(t, ctx, peer1, item.Record)
		applySyncRecords(t, ctx, peer2, item.Record)
	}
	if err := origin.ClearPushed(ctx, initVers); err != nil {
		t.Fatal(err)
	}

	clk.Advance(time.Second)
	res, err := origin.RecordWithResult(ctx, NewMemory{
		Kind:          KindLearning,
		Title:         "Consolidated A+B",
		Body:          "Alpha and Beta combined memory content for sync convergence",
		SupersedesIDs: []string{idA, idB},
		InheritRefs:   true,
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	batch, err := origin.PendingPush(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[string]syncwire.Record, len(batch))
	for _, item := range batch {
		byID[item.Record.ID] = item.Record
	}

	// Peer 1 applies D first, then A and B; Peer 2 applies A and B first, then D.
	applySyncRecords(t, ctx, peer1, byID[res.ID], byID[idA], byID[idB])
	applySyncRecords(t, ctx, peer2, byID[idA], byID[idB], byID[res.ID])

	assertPeerConverged(t, ctx, "peer1", peer1, res.ID, idA, idB)
	assertPeerConverged(t, ctx, "peer2", peer2, res.ID, idA, idB)
}

func TestConsolidateInactiveAndMissingTargets(t *testing.T) {
	clk := clock.NewFake(time.UnixMilli(4_000_000))
	e := newTestEngine(t, clk)
	ctx := context.Background()

	idActive, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Active", Body: "Still active memory alpha", Refs: []Ref{{Type: RefFile, Value: "active.go"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	idOld, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Old", Body: "Already superseded memory beta", Refs: []Ref{{Type: RefFile, Value: "old.go"}}, Pinned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Rate(ctx, RateInput{ID: idOld, SessionID: "s1", Verdict: VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	idRepl, _, _, _, err := e.RecordReplacing(ctx, NewMemory{
		Kind: KindLearning, Title: "Repl", Body: "Replacement for old memory gamma", SupersedesID: idOld,
	})
	if err != nil {
		t.Fatal(err)
	}

	// mustHold=true with a missing target must fail with ErrNotHeld and leave idActive untouched.
	_, err = e.RecordWithResult(ctx, NewMemory{
		Kind:          KindLearning,
		Title:         "Aborted",
		Body:          "Should not be committed",
		SupersedesIDs: []string{idActive, "missing-id"},
	}, true)
	if !errors.Is(err, ErrNotHeld) {
		t.Fatalf("expected ErrNotHeld, got %v", err)
	}
	stillActive, _ := e.GetByID(ctx, idActive)
	if stillActive.Status != "active" {
		t.Fatalf("idActive status = %q after rollback, want active", stillActive.Status)
	}

	// mustHold=false with [idActive, idOld] supersedes only idActive and does not inherit from idOld.
	res, err := e.RecordWithResult(ctx, NewMemory{
		Kind:          KindLearning,
		Title:         "Partial",
		Body:          "Consolidates active only",
		SupersedesIDs: []string{idActive, idOld},
		InheritRefs:   true,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.SupersededIDs) != 1 || res.SupersededIDs[0] != idActive {
		t.Fatalf("SupersededIDs = %v, want [%s]", res.SupersededIDs, idActive)
	}
	recOld, _ := e.GetByID(ctx, idOld)
	if recOld.SupersededBy != idRepl {
		t.Fatalf("already-superseded target superseded_by = %q, want %q", recOld.SupersededBy, idRepl)
	}
	recNew, _ := e.GetByID(ctx, res.ID)
	if recNew.Pinned || recNew.UpvoteCount != 0 || len(recNew.Refs) != 1 || recNew.Refs[0].Value != "active.go" {
		t.Fatalf("inherited from inactive target unexpectedly: %+v", recNew)
	}
}

func TestConsolidationNotHijackedByThirdNearDup(t *testing.T) {
	ctx := context.Background()
	for _, kind := range []Kind{KindLearning, KindBug, KindTodo} {
		t.Run(string(kind), func(t *testing.T) {
			e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
			idA, _, _, err := e.Record(ctx, NewMemory{
				Kind: kind, Title: "A", Body: "first target memory about retry policy",
				Pinned: kind == KindLearning,
				Refs:   []Ref{{Type: RefFile, Value: "a.go"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Rate(ctx, RateInput{ID: idA, SessionID: "s1", Verdict: VerdictVerified}); err != nil {
				t.Fatal(err)
			}
			idB, _, _, err := e.Record(ctx, NewMemory{
				Kind: kind, Title: "B", Body: "second target memory about backoff jitter",
				Refs: []Ref{{Type: RefFile, Value: "b.go"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			// Third active memory C is a near-duplicate of the consolidated body.
			consBody := "consolidated retry policy with full jitter backoff on transient errors"
			idC, _, _, err := e.Record(ctx, NewMemory{
				Kind: kind, Title: "C", Body: consBody + "!",
			})
			if err != nil {
				t.Fatal(err)
			}
			// Fourth active memory D shares a ref (a.go) and partial wording; for factual kinds
			// (KindBug, KindTodo) it must NOT appear in Conflicts.
			idD, _, _, err := e.Record(ctx, NewMemory{
				Kind: kind, Title: "D", Body: "completely different note about connection pooling",
				Refs: []Ref{{Type: RefFile, Value: "a.go"}},
			})
			if err != nil {
				t.Fatal(err)
			}

			res, err := e.RecordWithResult(ctx, NewMemory{
				Kind:          kind,
				Title:         "Consolidated",
				Body:          consBody,
				SupersedesIDs: []string{idA, idB},
				InheritRefs:   true,
			}, false)
			if err != nil {
				t.Fatal(err)
			}
			if res.Reinforced || res.ID == idC {
				t.Fatalf("consolidation hijacked by near-dup C: res=%+v idC=%s", res, idC)
			}
			if len(res.SupersededIDs) != 2 || res.SupersededIDs[0] != idA || res.SupersededIDs[1] != idB {
				t.Fatalf("SupersededIDs = %v, want [%s %s]", res.SupersededIDs, idA, idB)
			}
			recA, _ := e.GetByID(ctx, idA)
			recB, _ := e.GetByID(ctx, idB)
			if recA.Status != "superseded" || recB.Status != "superseded" {
				t.Fatalf("targets not superseded: A=%s B=%s", recA.Status, recB.Status)
			}
			recC, _ := e.GetByID(ctx, idC)
			if recC.Status != "active" || recC.ReinforcementCount != 0 {
				t.Fatalf("third memory C mutated: %+v", recC)
			}
			recNew, _ := e.GetByID(ctx, res.ID)
			if recNew.UpvoteCount != 1 || len(recNew.Refs) != 2 {
				t.Fatalf("expected inherited upvote & 2 refs on consolidated memory, got %+v", recNew)
			}
			if kind == KindLearning && !recNew.Pinned {
				t.Fatalf("expected Pinned inherited on consolidated learning")
			}

			var hasC, hasD bool
			for _, c := range res.Conflicts {
				if c.ID == idC && c.Reason == "similar wording" {
					hasC = true
				}
				if c.ID == idD {
					hasD = true
				}
			}
			if !hasC {
				t.Fatalf("expected third near-dup C in Conflicts with 'similar wording', got %+v", res.Conflicts)
			}
			if (kind == KindBug || kind == KindTodo) && hasD {
				t.Fatalf("factual kind %s should not include ref/middle-band conflict D, got %+v", kind, res.Conflicts)
			}
		})
	}
}

func TestRecordPrefersFirstActiveTargetForSupersedesID(t *testing.T) {
	ctx := context.Background()
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1_000_000)))
	inactiveID, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Body: "old inactive target"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Body: "intermediate replacement", SupersedesID: inactiveID}); err != nil {
		t.Fatal(err)
	}
	activeID, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Body: "active target to supersede"})
	if err != nil {
		t.Fatal(err)
	}
	newID, _, _, err := e.Record(ctx, NewMemory{
		Kind:          KindLearning,
		Body:          "final consolidated statement",
		SupersedesIDs: []string{inactiveID, activeID},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, _ := e.GetByID(ctx, newID)
	if rec.SupersedesID != activeID {
		t.Fatalf("SupersedesID = %q, want first active target %q", rec.SupersedesID, activeID)
	}
}
