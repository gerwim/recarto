package memory

import (
	"context"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
)

func TestForgetRemovesMemory(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()
	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindLearning, Title: "x", Body: "forget me please"})
	if err != nil {
		t.Fatal(err)
	}

	ok, err := e.Forget(ctx, id, "recorded in error")
	if err != nil || !ok {
		t.Fatalf("Forget = %v, %v; want true, nil", ok, err)
	}
	if rec, _ := e.GetByID(ctx, id); rec != nil {
		t.Error("memory still present after Forget")
	}
	recs, _ := e.List(ctx, ListFilter{})
	for _, r := range recs {
		if r.ID == id {
			t.Error("forgotten memory still listed")
		}
	}
	set, _ := e.Recall(ctx, RecallQuery{TaskHint: "forget me please"})
	for _, r := range set.Results {
		if r.Record.ID == id {
			t.Error("forgotten memory still a recall candidate")
		}
	}
}

func TestForgetUnknownIDIsNoOp(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ok, err := e.Forget(context.Background(), "nope", "")
	if err != nil || ok {
		t.Fatalf("Forget unknown = %v, %v; want false, nil", ok, err)
	}
}

func TestForgetCoversLaterImportedClock(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1000)))
	ctx := t.Context()
	im := ImportMemory{ID: "remote", Kind: KindLearning, Body: "the peer clock is ahead", CreatedAt: 4000}
	if out, _, err := e.ImportMemory(ctx, im); err != nil || out != ImportInserted {
		t.Fatalf("seed: %v, %v", out, err)
	}
	alias := im
	alias.ID, alias.CreatedAt = "alias", 5000
	if out, _, err := e.ImportMemory(ctx, alias); err != nil || out != ImportReinforced {
		t.Fatalf("seed alias: %v, %v", out, err)
	}
	if ok, err := e.Forget(ctx, im.ID, "obsolete"); err != nil || !ok {
		t.Fatalf("forget: %v, %v", ok, err)
	}
	pending, err := e.PendingTombstones(ctx)
	if err != nil || len(pending) != 1 || pending[0].UpdatedAt < alias.CreatedAt {
		t.Errorf("a peer could ignore this deletion: %+v, %v", pending, err)
	}
	for _, record := range []ImportMemory{im, alias} {
		if out, _, err := e.ImportMemory(ctx, record); err != nil || out != ImportSkipped {
			t.Fatalf("replayed forgotten note %q: %v, %v", record.ID, out, err)
		}
	}
}
