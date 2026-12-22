package memory

import (
	"slices"
	"testing"
)

func queuedNotes(tb testing.TB, count int) *Engine {
	tb.Helper()
	e := newAnchoredStore(tb, count)
	if _, err := e.st.DB.ExecContext(tb.Context(), `
		INSERT INTO memory_sync_outbox(memory_id, updated_at)
		SELECT id, updated_at+17 FROM memories`); err != nil {
		tb.Fatal(err)
	}
	return e
}

func TestPendingPushIncludesRefsAndVotesAcrossBatches(t *testing.T) {
	const count = 1021
	e := queuedNotes(t, count)
	got, err := e.PendingPush(t.Context())
	if err != nil || len(got) != count {
		t.Fatalf("got %d queued records, %v", len(got), err)
	}
	seen := map[string]bool{}
	for _, item := range got {
		r := item.Record
		if seen[r.ID] || item.Version != r.UpdatedAt+17 || len(r.Refs) != 3 || len(r.Votes) != 1 || r.Votes[0].SessionID != "session-"+r.ID {
			t.Fatalf("mismatched outbox data: %+v", item)
		}
		seen[r.ID] = true
	}
}

func BenchmarkMemoryReads(b *testing.B) {
	const count = 1000
	e := queuedNotes(b, count)
	ctx := b.Context()
	b.Run("pending", func(b *testing.B) {
		for b.Loop() {
			if got, err := e.PendingPush(ctx); err != nil || len(got) != count {
				b.Fatalf("got %d, %v", len(got), err)
			}
		}
	})
	b.Run("list", func(b *testing.B) {
		for b.Loop() {
			if got, err := e.List(ctx, ListFilter{}); err != nil || len(got) != count {
				b.Fatalf("got %d, %v", len(got), err)
			}
		}
	})
	b.Run("get", func(b *testing.B) {
		for b.Loop() {
			if got, err := e.GetByID(ctx, "rule0001"); err != nil || got == nil {
				b.Fatalf("got %v, %v", got, err)
			}
		}
	})
}

func TestPendingPushDoesNotDropDamagedMetadata(t *testing.T) {
	e := queuedNotes(t, 2)
	ctx := t.Context()
	if _, err := e.st.DB.ExecContext(ctx, `UPDATE memories SET extra='{' WHERE id='rule0001'`); err != nil {
		t.Fatal(err)
	}
	if got, err := e.PendingPush(ctx); err == nil || len(got) != 0 {
		t.Fatalf("got %d queued records, %v, want an error and no partial data", len(got), err)
	}
	if _, err := e.st.DB.ExecContext(ctx, `UPDATE memories SET extra='{"root_cause":"fixed"}' WHERE id='rule0001'`); err != nil {
		t.Fatal(err)
	}
	if got, err := e.PendingPush(ctx); err != nil || len(got) != 2 || got[1].Record.Extra["root_cause"] != "fixed" {
		t.Fatalf("retry lost queued records or metadata: %+v, %v", got, err)
	}
}

func TestWalkPendingBoundsRawTextAndStopsAtInitialQueueEnd(t *testing.T) {
	e := queuedNotes(t, 4)
	if _, err := e.st.DB.Exec(`UPDATE memories SET body=printf('%.*c',4194304,'b') WHERE id='rule0000'`); err != nil {
		t.Fatal(err)
	}
	var sizes []int
	err := e.WalkPending(t.Context(), 20, func(page []PendingPushItem) error {
		sizes = append(sizes, len(page))
		if len(sizes) == 1 {
			if _, err := e.st.DB.Exec(`INSERT INTO memories(id,kind,title,created_at,updated_at) VALUES('z','learning','Later',5,5);
    INSERT INTO memory_sync_outbox(memory_id,updated_at) VALUES('z',5)`); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil || !slices.Equal(sizes, []int{1, 3}) {
		t.Fatalf("sizes %v, err=%v", sizes, err)
	}
}
