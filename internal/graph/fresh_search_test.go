package graph

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
)

func TestCheckAndSearch(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t)
	wt := t.TempDir()
	gitInit(t, wt)
	writeFile(t, wt, "file.go", "package p\nfunc Before(){}")
	const wait = 10 * time.Second
	expect := func(search func(context.Context) error, used bool, billed int64) {
		t.Helper()
		fresh, ok := e.CheckAndSearch(ctx, wt, wait, search)
		if fresh.State != Fresh || ok != used {
			t.Errorf("freshness %+v used=%t want %t", fresh, ok, used)
		}
		if got, err := e.led.Get(ctx, "lifetime", "graph_queries"); err != nil || got != billed {
			t.Errorf("billed %d, want %d: %v", got, billed, err)
		}
	}
	expect(func(context.Context) error { t.Fatal("queried unfinished graph"); return nil }, false, 0)
	lookup := func(name string) func(context.Context) error {
		return func(c context.Context) error {
			found, err := e.Search(c, wt, name, "", "", 5)
			if err == nil && (len(found) != 1 || found[0].Name != name) {
				t.Errorf("query %s: %v", name, found)
			}
			return err
		}
	}
	expect(lookup("Before"), true, 1)
	expect(func(c context.Context) error {
		e.countSearch(c)
		return errors.New("incomplete")
	}, false, 1)
	expect(func(c context.Context) error {
		err := lookup("Before")(c)
		if _, err := e.st.DB.Exec("INSERT INTO meta VALUES ('other','concurrent')"); err != nil {
			t.Fatal(err)
		}
		return err
	}, false, 1)
	expect(func(context.Context) error { t.Fatal("retried while writers are active"); return nil }, false, 1)
	e.clk.(*clock.Fake).Advance(searchBackoff)
	writeBumped(t, wt, "file.go", "package p\nfunc After(){}")
	expect(func(c context.Context) error {
		e.countSearch(c)
		select {
		case <-c.Done():
		case <-time.After(wait):
			t.Fatal("stale lookup was not cancelled")
		}
		// A callback that ignores cancellation must not reuse its result.
		return nil
	}, false, 1)
	expect(lookup("After"), true, 2)
	e.st.DB.SetMaxOpenConns(1)
	expect(func(context.Context) error { t.Fatal("unexpected lookup"); return nil }, false, 2)
}

func TestCheckAndSearchRejectsConcurrentPublish(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t)
	wt := t.TempDir()
	gitInit(t, wt)
	publish := func(name string) {
		t.Helper()
		writeBumped(t, wt, "file.go", "package p\nfunc "+name+"(){}")
		if err := e.ReconcileIfStale(ctx, wt, NewSource(wt), WorktreeToken(ctx, wt, "")); err != nil {
			t.Fatal(err)
		}
	}
	publish("FirstDelivery")
	// Complete another index between the lookup and the validation,
	// regardless of which checkout the concurrent Git command sees.
	fresh, ok := e.CheckAndSearch(ctx, wt, 10*time.Second, func(lookup context.Context) error {
		hits, err := e.Search(lookup, wt, "FirstDelivery", "", "", 5)
		if err != nil || len(hits) != 1 || hits[0].Name != "FirstDelivery" {
			t.Fatalf("initial search: %v, %v", hits, err)
		}
		publish("FinalDelivery")
		return nil
	})
	if ok || fresh.State != Fresh || !e.graphFresh(ctx, wt, WorktreeToken(ctx, wt, "")) {
		t.Fatalf("used=%t, freshness=%+v", ok, fresh)
	}
	if n, err := e.led.Get(ctx, "lifetime", "graph_queries"); err != nil || n != 0 {
		t.Fatalf("discarded query billed %d: %v", n, err)
	}
	hits, err := e.Search(ctx, wt, "FinalDelivery", "", "", 5)
	if err != nil || len(hits) != 1 || hits[0].Name != "FinalDelivery" {
		t.Fatalf("after publish: %v, %v", hits, err)
	}
}

func TestCheckAndSearchCancellation(t *testing.T) {
	e := newTestEngine(t)
	wt := t.TempDir()
	gitInit(t, wt)
	writeFile(t, wt, "file.go", "package p\nfunc Start(){}")
	if err := e.ReconcileIfStale(t.Context(), wt, NewSource(wt), WorktreeToken(t.Context(), wt, "")); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fresh, ok := e.CheckAndSearch(ctx, wt, 0, func(context.Context) error {
		cancel()
		return nil
	})
	if ok || fresh.State == Fresh || ctx.Err() == nil {
		t.Fatalf("used=%t, freshness=%+v, context error=%v", ok, fresh, ctx.Err())
	}
}
