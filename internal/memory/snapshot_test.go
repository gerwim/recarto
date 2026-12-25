package memory

import (
	"errors"
	"testing"
)

func TestImportSnapshotRetriesFromStart(t *testing.T) {
	e, _, _ := newTestEngineWithFakeClock(t)
	ctx := t.Context()
	attempts := 0
	read := func(add func(ImportMemory) error) error {
		attempts++
		im := ImportMemory{ID: "one", Kind: KindLearning, Body: "ensure outputs are flushed before returning"}
		if err := add(im); err != nil {
			return err
		}
		if attempts == 1 {
			return errors.New("SQLITE_BUSY")
		}
		im.ID = "two"
		if err := add(im); err != nil {
			return err
		}
		return add(im)
	}

	want := ImportStats{Inserted: 1, Reinforced: 1, Skipped: 1}
	if got, err := e.ImportSnapshot(ctx, "digest", read); err != nil || got != want {
		t.Fatalf("got %+v and %v, want %+v", got, err, want)
	}
	if got, err := e.ImportSnapshot(ctx, "digest", read); err != nil || got != (ImportStats{}) {
		t.Fatalf("replayed committed snapshot: %+v, %v", got, err)
	}
	if attempts != 2 {
		t.Fatalf("read snapshot %d times, want 2", attempts)
	}
	if n, err := e.led.Get(ctx, "lifetime", "memories_recorded"); err != nil || n != 2 {
		t.Fatalf("recorded %d memories after a retry: %v", n, err)
	}
}

func TestImportSnapshotRollsBackOnDigestFailure(t *testing.T) {
	e, st, _ := newTestEngineWithFakeClock(t)
	ctx := t.Context()
	if _, err := st.DB.ExecContext(ctx, `CREATE TRIGGER reject_snapshot BEFORE INSERT ON meta
		WHEN new.key = 'snapshot_hash' BEGIN SELECT RAISE(ABORT, 'digest unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	stats, err := e.ImportSnapshot(ctx, "digest", func(add func(ImportMemory) error) error {
		return add(ImportMemory{ID: "note", Kind: KindLearning, Body: "fragile data"})
	})
	if err == nil || stats != (ImportStats{}) {
		t.Fatalf("got %+v, %v on digest write failure", stats, err)
	}
	if n, err := e.led.Get(ctx, "lifetime", "memories_recorded"); err != nil || n != 0 {
		t.Fatalf("recorded %d memories on failed commit: %v", n, err)
	}
	if got, err := e.GetByID(ctx, "note"); err != nil || got != nil {
		t.Fatalf("record after failed commit: %+v, %v", got, err)
	}
}
