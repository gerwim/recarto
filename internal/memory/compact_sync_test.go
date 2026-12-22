package memory

import (
	"fmt"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/syncwire"
)

func TestCompactRemembersDuplicateIdentityAcrossCleanup(t *testing.T) {
	for _, gc := range []bool{false, true} {
		t.Run(fmt.Sprintf("afterGC=%t", gc), func(t *testing.T) {
			e := newTestEngine(t, clock.NewFake(time.UnixMilli(4000)))
			const body = "Load the authentication client before opening a stream"
			ctx := t.Context()
			a := insertActive(t, e, KindLearning, body, 1)
			b := insertActive(t, e, KindLearning, body, 2)
			if b < a {
				a, b = b, a
			}
			record, err := e.GetByID(ctx, b)
			if err != nil {
				t.Fatal(err)
			}
			original := ToWireRecord(record)
			if rep, err := e.Compact(ctx, CompactOptions{Force: true}); err != nil || rep.Deduped != 1 {
				t.Fatalf("merge: %+v %v", rep, err)
			}
			if gc {
				if rep, err := e.Compact(ctx, CompactOptions{Force: true}); err != nil || rep.SupersededGCd != 1 {
					t.Fatalf("collection: %+v %v", rep, err)
				}
			}
			if out, id, err := e.SyncApply(ctx, original); err != nil || out != SyncNoop || id != a {
				t.Errorf("replayed HTTP copy = %v, %q, %v, want unchanged %q", out, id, err, a)
			}
			if out, _, err := e.ImportMemory(ctx, ImportMemory{ID: b, Kind: KindLearning, Body: body, CreatedAt: 1}); err != nil || out != ImportSkipped {
				t.Errorf("replayed snapshot = %v, %v", out, err)
			}
			if winner, err := e.GetByID(ctx, a); err != nil || winner == nil || winner.ReinforcementCount != 1 {
				t.Errorf("replay changed canonical: %+v %v", winner, err)
			}
			edited := original
			edited.Body = "Instead validate incoming product identifiers in the billing service"
			edited.UpdatedAt = 6000
			if _, id, err := e.SyncApply(ctx, edited); err != nil || id != b {
				t.Fatalf("separate edit: %q, %v", id, err)
			}
			if _, id, err := e.SyncApply(ctx, syncwire.Record{ID: b, Deleted: true, UpdatedAt: 7000}); err != nil || id != b {
				t.Errorf("delete targeted %q, %v", id, err)
			}
			if statusOf(t, e, a) != "active" {
				t.Error("wrong note removed after distinct edit")
			}
		})
	}
}

func TestSyncCannotSupersedeCanonicalWithItself(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1000)))
	ctx := t.Context()
	rec := syncwire.Record{ID: "first", Kind: "learning", Body: "Separate billing credentials from user profile data", UpdatedAt: 100}
	if out, _, err := e.SyncApply(ctx, rec); err != nil || out != SyncInserted {
		t.Fatal(out, err)
	}
	rec.ID = "alias"
	if out, _, err := e.SyncApply(ctx, rec); err != nil || out != SyncReinforced {
		t.Fatal(out, err)
	}
	rec.Status, rec.SupersededBy = "superseded", "first"
	rec.UpdatedAt = 2000
	rec.Votes = []syncwire.Vote{{SessionID: "peer", Verdict: "verified", At: 1700}}
	if _, _, err := e.SyncApply(ctx, rec); err != nil {
		t.Fatal(err)
	}
	// The opposite merge direction on the remote peer also resolves back
	// to "first" in this store.
	rec.ID, rec.SupersededBy = "first", "alias"
	rec.UpdatedAt = 3000
	if _, _, err := e.SyncApply(ctx, rec); err != nil {
		t.Fatal(err)
	}
	r, err := e.GetByID(ctx, "first")
	if err != nil || r == nil || r.Status != "active" || r.UpvoteCount != 1 || r.SupersededBy != "" {
		t.Fatalf("self-supersession: %+v, %v", r, err)
	}
}
