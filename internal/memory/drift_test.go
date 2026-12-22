package memory

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

type mutableFakeResolver struct {
	indexed  bool
	dangling map[string]bool
	hashes   map[string]string
	symFiles map[string][]string
}

func (m *mutableFakeResolver) Dangling(_ context.Context, _ string, refs []Ref) ([]Ref, error) {
	if !m.indexed {
		return nil, nil
	}
	var out []Ref
	for _, r := range refs {
		if m.dangling[r.Value] {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *mutableFakeResolver) ResolveRefs(_ context.Context, _ string, refs []Ref) ([]ResolvedRef, bool, error) {
	if !m.indexed {
		return nil, false, nil
	}
	out := make([]ResolvedRef, 0, len(refs))
	for _, r := range refs {
		if r.Type != RefFile && r.Type != RefSymbol {
			continue
		}
		if m.dangling[r.Value] {
			out = append(out, ResolvedRef{Ref: r, Present: false})
			continue
		}
		out = append(out, ResolvedRef{
			Ref:     r,
			Present: true,
			Hash:    m.hashes[r.Value],
			Files:   m.symFiles[r.Value],
		})
	}
	return out, true, nil
}

func TestAnchorSnapshotVerifyReplacementAndLegacyBackfill(t *testing.T) {
	clk := clock.NewFake(time.Unix(1_700_000_000, 0))
	e := newTestEngine(t, clk)
	res := &mutableFakeResolver{
		indexed:  true,
		dangling: map[string]bool{},
		hashes:   map[string]string{"a.go": "1111111111111111", "Foo": "aaaaaaaaaaaaaaaa"},
		symFiles: map[string][]string{"Foo": {"a.go"}},
	}
	e.SetRefResolver(res)
	ctx := context.Background()

	// 1. Record snapshots current hashes.
	id, _, _, err := e.Record(ctx, NewMemory{
		Kind:     KindLearning,
		Title:    "Foo behavior",
		Body:     "Foo computes X reliably in a.go",
		Worktree: "/wt",
		Refs: []Ref{
			{Type: RefFile, Value: "a.go"},
			{Type: RefSymbol, Value: "Foo"},
			{Type: RefTag, Value: "core"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec, err := e.GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	refHash := func(r *Record, val string) string {
		for _, x := range r.Refs {
			if x.Value == val {
				return x.AnchorHash
			}
		}
		return ""
	}
	if refHash(rec, "a.go") != "1111111111111111" || refHash(rec, "Foo") != "aaaaaaaaaaaaaaaa" || refHash(rec, "core") != "" {
		t.Fatalf("unexpected snapshotted refs: %+v", rec.Refs)
	}

	// 2. Editing Foo triggers drift; ListDrifted returns it.
	res.hashes["Foo"] = "bbbbbbbbbbbbbbbb"
	driftedList, err := e.ListDrifted(ctx, "/wt", "")
	if err != nil || len(driftedList) != 1 || driftedList[0].Record.ID != id {
		t.Fatalf("ListDrifted = (%+v, %v), want %s", driftedList, err, id)
	}

	// Workspace (worktree == "") reports no drift.
	if d, dr, err := e.EvaluateRefs(ctx, "", rec); err != nil || len(d) != 0 || len(dr) != 0 {
		t.Fatalf("expected no drift for workspace, got (%v, %v, %v)", d, dr, err)
	}

	// 3. Rating verified (session s1) snapshots updated hash and clears drift.
	clk.Advance(time.Second)
	rr, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictVerified, Worktree: "/wt"})
	if err != nil || rr.Action != RateActionVerified {
		t.Fatalf("Rate(verified) = (%+v, %v)", rr, err)
	}
	rec2, _ := e.GetByID(ctx, id)
	if refHash(rec2, "Foo") != "bbbbbbbbbbbbbbbb" {
		t.Fatalf("expected refreshed hash, got %q", refHash(rec2, "Foo"))
	}
	if _, dr, _ := e.EvaluateRefs(ctx, "/wt", rec2); len(dr) != 0 {
		t.Fatalf("expected drift cleared after verify, got %v", dr)
	}

	// 4. Same-session re-verification after another edit must NOT short-circuit as unchanged.
	res.hashes["Foo"] = "cccccccccccccccc"
	clk.Advance(time.Second)
	rrSame, err := e.Rate(ctx, RateInput{ID: id, SessionID: "s1", Verdict: VerdictVerified, Worktree: "/wt"})
	if err != nil || rrSame.Action != RateActionVerified {
		t.Fatalf("same-session re-verify = (%+v, %v), want verified", rrSame, err)
	}
	rec3, _ := e.GetByID(ctx, id)
	if refHash(rec3, "Foo") != "cccccccccccccccc" || rec3.LastVerifiedAt <= rec2.LastVerifiedAt {
		t.Fatalf("same-session re-verify did not refresh hash/last_verified_at: %+v", rec3)
	}

	// 5. Legacy memory with empty AnchorHash never drifts until verified, then detects future drift.
	legID, _, _, err := e.Record(ctx, NewMemory{
		Kind:  KindDecision,
		Title: "Legacy unhashed",
		Body:  "Legacy decision body without worktree at record time",
		Refs:  []Ref{{Type: RefSymbol, Value: "Foo"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	legRec, _ := e.GetByID(ctx, legID)
	if _, dr, _ := e.EvaluateRefs(ctx, "/wt", legRec); len(dr) != 0 {
		t.Fatalf("legacy unhashed ref must not drift, got %v", dr)
	}
	clk.Advance(time.Second)
	if _, err := e.Rate(ctx, RateInput{ID: legID, SessionID: "s2", Verdict: VerdictVerified, Worktree: "/wt"}); err != nil {
		t.Fatal(err)
	}
	res.hashes["Foo"] = "dddddddddddddddd"
	legRec2, _ := e.GetByID(ctx, legID)
	if _, dr, _ := e.EvaluateRefs(ctx, "/wt", legRec2); len(dr) != 1 || dr[0].Value != "Foo" {
		t.Fatalf("expected backfilled legacy ref to detect drift, got %v", dr)
	}

	// 6. Replacement with InheritRefs snapshots current worktree hashes (not stale hashes).
	clk.Advance(time.Second)
	repOut, err := e.Rate(ctx, RateInput{
		ID:        legID,
		SessionID: "s3",
		Verdict:   VerdictOutdated,
		Reason:    "updated",
		Worktree:  "/wt",
		Replacement: &RateReplacement{
			Title:       "Updated Foo decision",
			Body:        "Replacement body describing Foo after dddddddd",
			InheritRefs: true,
			Worktree:    "/wt",
		},
	})
	if err != nil || repOut.Action != RateActionSuperseded {
		t.Fatalf("replacement Rate = (%+v, %v)", repOut, err)
	}
	repRec, _ := e.GetByID(ctx, repOut.ReplacementID)
	if refHash(repRec, "Foo") != "dddddddddddddddd" {
		t.Fatalf("replacement did not snapshot current hash: %+v", repRec.Refs)
	}
}

func TestFixedClockNearDupLocalRefreshAdvancesMonotonically(t *testing.T) {
	// Fixed clock regression: lexicographically smaller hashes on repeated
	// near-duplicate recordings must overwrite the stored hash and bump updated_at.
	clk := clock.NewFake(time.Unix(1_700_000_000, 0))
	e := newTestEngine(t, clk)
	res := &mutableFakeResolver{
		indexed:  true,
		dangling: map[string]bool{},
		hashes:   map[string]string{"a.go": "a63d428530c8b5b9"},
	}
	e.SetRefResolver(res)
	ctx := context.Background()

	body := "package p func S() int returns integer value for drift test"
	id1, reinf1, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "S returns int", Body: body, Worktree: "/wt",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	if err != nil || reinf1 {
		t.Fatalf("first Record = (%s, %v, %v)", id1, reinf1, err)
	}
	r0, _ := e.GetByID(ctx, id1)

	// Edit 1: lexicographically smaller hash, fixed clock.
	res.hashes["a.go"] = "0632347b9fca3188"
	id2, reinf2, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "S returns int", Body: body, Worktree: "/wt",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	if err != nil || !reinf2 || id2 != id1 {
		t.Fatalf("second Record = (%s, %v, %v), want reinforce %s", id2, reinf2, err, id1)
	}
	r1, _ := e.GetByID(ctx, id1)
	if r1.Refs[0].AnchorHash != "0632347b9fca3188" || r1.UpdatedAt <= r0.UpdatedAt {
		t.Fatalf("first refresh failed: hash=%q updatedAt=%d (prev %d)", r1.Refs[0].AnchorHash, r1.UpdatedAt, r0.UpdatedAt)
	}
	if _, dr, _ := e.EvaluateRefs(ctx, "/wt", r1); len(dr) != 0 {
		t.Fatalf("expected zero drift after first refresh, got %v", dr)
	}

	// Edit 2: another edit, still same fixed clock!
	res.hashes["a.go"] = "0101010101010101"
	id3, reinf3, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "S returns int", Body: body, Worktree: "/wt",
		Refs: []Ref{{Type: RefFile, Value: "a.go"}},
	})
	if err != nil || !reinf3 || id3 != id1 {
		t.Fatalf("third Record = (%s, %v, %v)", id3, reinf3, err)
	}
	r2, _ := e.GetByID(ctx, id1)
	if r2.Refs[0].AnchorHash != "0101010101010101" || r2.UpdatedAt <= r1.UpdatedAt {
		t.Fatalf("second refresh failed: hash=%q updatedAt=%d (prev %d)", r2.Refs[0].AnchorHash, r2.UpdatedAt, r1.UpdatedAt)
	}
	if _, dr, _ := e.EvaluateRefs(ctx, "/wt", r2); len(dr) != 0 {
		t.Fatalf("expected zero drift after second refresh, got %v", dr)
	}
}

func TestRecallApplies085xDriftDemotion(t *testing.T) {
	clk := clock.NewFake(time.Unix(1_700_000_000, 0))
	e := newTestEngine(t, clk)
	res := &mutableFakeResolver{
		indexed:  true,
		dangling: map[string]bool{},
		hashes:   map[string]string{"fresh.go": "1111111111111111", "stale.go": "2222222222222222"},
	}
	e.SetRefResolver(res)
	ctx := context.Background()

	if _, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "fresh", Body: "shared recall token alpha beta gamma delta epsilon zeta eta theta", Worktree: "/wt",
		Refs: []Ref{{Type: RefFile, Value: "fresh.go"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "stale", Body: "shared recall token iota kappa lambda mu nu xi omicron pi", Worktree: "/wt",
		Refs: []Ref{{Type: RefFile, Value: "stale.go"}},
	}); err != nil {
		t.Fatal(err)
	}

	// The titles and bodies can have different textual relevance. Measure
	// each note against itself while changing only the second file's hash.
	q := RecallQuery{TaskHint: "shared recall token", Worktree: "/wt", TokenBudget: 100000}
	lookup := func() (RecallResult, RecallResult) {
		t.Helper()
		set, err := e.Recall(ctx, q)
		if err != nil {
			t.Fatal(err)
		}
		var fresh, stale RecallResult
		for _, r := range set.Results {
			switch r.Record.Title {
			case "fresh":
				fresh = r
			case "stale":
				stale = r
			}
		}
		if fresh.Record == nil || stale.Record == nil || fresh.Score <= 0 || stale.Score <= 0 {
			t.Fatalf("expected both scored records, got %+v", set.Results)
		}
		return fresh, stale
	}
	control, before := lookup()
	res.hashes["stale.go"] = "3333333333333333"
	fresh, stale := lookup()
	if fresh.Score != control.Score {
		t.Fatalf("unchanged record's score changed from %f to %f", control.Score, fresh.Score)
	}
	ratio := stale.Score / before.Score
	if math.Abs(ratio-0.85) > 1e-6 {
		t.Fatalf("score ratio = %.6f, want 0.85 (before=%f after=%f)", ratio, before.Score, stale.Score)
	}
	if !strings.Contains(stale.Caveat(), "anchored code changed since last verified: stale.go") {
		t.Fatalf("unexpected drift caveat: %q", stale.Caveat())
	}
}

func TestSyncAnchorHashWireMergeAndConvergence(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.Unix(1_700_000_000, 0))
	e := newTestEngine(t, clk)

	// ToWireRecord omits empty anchor_hash and emits non-empty anchor_hash.
	wire := ToWireRecord(&Record{
		ID: "m1", Kind: KindLearning, Title: "t", Body: "b",
		Refs: []Ref{
			{Type: RefFile, Value: "a.go", AnchorHash: "aaaa1111aaaa1111"},
			{Type: RefTag, Value: "tag1"},
		},
	})
	raw, err := json.Marshal(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"anchor_hash":"aaaa1111aaaa1111"`) || strings.Contains(string(raw), `"tag1","anchor_hash"`) {
		t.Fatalf("unexpected wire JSON: %s", raw)
	}

	// Fresh-store pull persists synced anchor_hash.
	rec := syncwire.Record{
		ID: "sync-m1", Kind: "learning", Title: "Synced", Body: "synced memory body unique alpha",
		Status: "active", CreatedAt: 100, UpdatedAt: 100,
		Refs: []syncwire.Ref{{Type: "file", Value: "a.go", AnchorHash: "1111111111111111"}},
	}
	var seq int64
	out, _, err := e.SyncApplyTx(ctx, rec, func(_ store.Conn, _ SyncOutcome, _ string) error { seq++; return nil })
	if err != nil || out != SyncInserted {
		t.Fatalf("SyncApply insert = (%v, %v)", out, err)
	}
	got, _ := e.GetByID(ctx, "sync-m1")
	if len(got.Refs) != 1 || got.Refs[0].AnchorHash != "1111111111111111" {
		t.Fatalf("fresh pull did not persist anchor_hash: %+v", got.Refs)
	}

	// Empty incoming hash never overwrites non-empty local hash.
	recEmpty := rec
	recEmpty.UpdatedAt = 200
	recEmpty.Refs = []syncwire.Ref{{Type: "file", Value: "a.go", AnchorHash: ""}}
	out, _, err = e.SyncApplyTx(ctx, recEmpty, nil)
	if err != nil || out != SyncUpdated {
		t.Fatalf("empty-hash sync = (%v, %v), want SyncUpdated", out, err)
	}
	got, _ = e.GetByID(ctx, "sync-m1")
	if got.Refs[0].AnchorHash != "1111111111111111" {
		t.Fatalf("empty incoming hash overwrote local hash: %+v", got.Refs)
	}

	// Hash-only change with newer last_verified_at (and unchanged updated_at) returns SyncUpdated and bumps seq.
	recVerified := rec
	recVerified.UpdatedAt = 100 // intentionally NOT advancing updated_at
	recVerified.Votes = []syncwire.Vote{{SessionID: "s-remote", Verdict: "verified", At: 300}}
	recVerified.Refs = []syncwire.Ref{{Type: "file", Value: "a.go", AnchorHash: "2222222222222222"}}
	prevSeq := seq
	out, _, err = e.SyncApplyTx(ctx, recVerified, func(_ store.Conn, _ SyncOutcome, _ string) error { seq++; return nil })
	if err != nil || out != SyncUpdated || seq != prevSeq+1 {
		t.Fatalf("hash-only verified sync = (%v, seq=%d->%d, err=%v), want SyncUpdated and seq+1", out, prevSeq, seq, err)
	}
	got, _ = e.GetByID(ctx, "sync-m1")
	if got.Refs[0].AnchorHash != "2222222222222222" {
		t.Fatalf("newer last_verified_at hash did not win: %+v", got.Refs)
	}

	// Replay is SyncNoop and does not bump seq.
	out, _, err = e.SyncApplyTx(ctx, recVerified, func(_ store.Conn, _ SyncOutcome, _ string) error { seq++; return nil })
	if err != nil || out != SyncNoop || seq != prevSeq+1 {
		t.Fatalf("replay = (%v, seq=%d, err=%v), want SyncNoop", out, seq, err)
	}

	// Near-duplicate sync merge persists incoming anchor_hash.
	nearDup := syncwire.Record{
		ID: "sync-m2", Kind: "learning", Title: "Synced dup", Body: "synced memory body unique alpha",
		Status: "active", CreatedAt: 400, UpdatedAt: 400,
		Votes: []syncwire.Vote{{SessionID: "s-dup", Verdict: "verified", At: 400}},
		Refs:  []syncwire.Ref{{Type: "file", Value: "a.go", AnchorHash: "3333333333333333"}},
	}
	out, canon, err := e.SyncApplyTx(ctx, nearDup, nil)
	if err != nil || out != SyncReinforced || canon != "sync-m1" {
		t.Fatalf("near-dup sync = (%v, %s, %v)", out, canon, err)
	}
	got, _ = e.GetByID(ctx, "sync-m1")
	if got.Refs[0].AnchorHash != "3333333333333333" {
		t.Fatalf("near-dup sync did not persist newer anchor_hash: %+v", got.Refs)
	}
}
