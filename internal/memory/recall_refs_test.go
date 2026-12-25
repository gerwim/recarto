package memory

import (
	"context"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

func TestRecallCountsEachRequestedRefOnce(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(123)))
	ctx := t.Context()
	file := Ref{Type: RefFile, Value: "store.go"}
	sym := Ref{Type: RefSymbol, Value: "Save"}
	id, _, _, err := e.Record(ctx, NewMemory{Kind: KindDecision, Title: "Store writes",
		Body: "Serialize commits", Refs: []Ref{file, sym}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		files, symbols []string
		want           float64
	}{
		{[]string{"store.go", "store.go"}, nil, 0.5},
		{[]string{"store.go", "store.go"}, []string{"Save", "Save"}, 1},
		{[]string{"store.go", "Save"}, []string{"Save", "Save"}, 2.0 / 3},
	} {
		got, err := e.Ranked(ctx, RecallQuery{Files: tt.files, Symbols: tt.symbols})
		if err != nil || len(got) != 1 || got[0].Record.ID != id || got[0].Signals["structural"] != tt.want {
			t.Errorf("files %q symbols %q, want structural=%v, got %+v, %v", tt.files, tt.symbols, tt.want, got, err)
		}
	}
}

func TestRecallRetiredRefDoesNotAdmitUnrelatedPin(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(123)))
	e.SetEmbedder(nil)
	e.floor = true
	ctx := t.Context()
	file := "retired.go"
	old, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindLearning, Title: "Data cleanup", Body: "Delete temporary rows",
		Refs: []Ref{{Type: RefFile, Value: file}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := e.Record(ctx, NewMemory{
		Kind: KindDoNotRepeat, Pinned: true, Title: "Badge layout", Body: "Keep the icon on the left",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.st.DB.ExecContext(ctx, `UPDATE memories SET status='superseded' WHERE id=?`, old); err != nil {
		t.Fatal(err)
	}
	got, err := e.Ranked(ctx, RecallQuery{Files: []string{file}})
	if err != nil || len(got) != 0 {
		t.Fatalf("a retired match must not count: %v, %v", got, err)
	}
}

func newAnchoredStore(tb testing.TB, count int) *Engine {
	tb.Helper()
	st, err := store.Open(filepath.Join(tb.TempDir(), "store.db"))
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() { _ = st.Close() })
	ctx := tb.Context()
	clk := clock.NewFake(time.UnixMilli(123))
	e := New(st, ledger.New(st), clk)
	if err := st.WriteTx(ctx, func(c store.Conn) error {
		for i := range count {
			id := fmt.Sprintf("rule%04d", i)
			m := NewMemory{Kind: KindLearning, Title: id, Body: "Use the local cache", Refs: []Ref{
				{Type: RefFile, Value: "store.go", AnchorHash: "a"},
				{Type: RefSymbol, Value: id, AnchorHash: id},
				{Type: RefTag, Value: "database"},
			}}
			text := BuildSearchText(m.Title, m.Body, m.Refs)
			if err := e.insert(ctx, c, id, m, text, 0, [lshBands]uint64{}, clk.Now().UnixMilli(), nil); err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx, `INSERT INTO memory_votes(memory_id, session_id, verdict, reason, at)
                VALUES (?, ?, 'verified', '', 1)`, id, "session-"+id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		tb.Fatal(err)
	}
	return e
}

func TestRecallLoadsReferencesAcrossBatches(t *testing.T) {
	const count = 524
	e := newAnchoredStore(t, count)
	ctx := t.Context()
	var ids []string
	for i := range count {
		ids = append(ids, fmt.Sprintf("rule%04d", i))
	}
	// Each note shares the file and tag but has its own symbol.
	got, err := e.Ranked(ctx, RecallQuery{Symbols: ids, Files: []string{"store.go"}, Limit: math.MaxInt})
	if err != nil || len(got) != count {
		t.Fatalf("got %d results, %v", len(got), err)
	}
	var records []*Record
	for _, hit := range got {
		r := hit.Record
		records = append(records, r)
		want := Ref{Type: RefSymbol, Value: r.ID, AnchorHash: r.ID}
		if len(r.Refs) != 3 || !slices.Contains(r.Refs, want) || hit.Signals["structural"] != 2.0/(count+2) {
			t.Fatalf("bad overlap or refs: %s: %v, %v", r.ID, r.Refs, hit.Signals)
		}
	}
	if err := loadVotes(ctx, e.st.DB, records); err != nil {
		t.Fatal(err)
	}
	for _, r := range records {
		if len(r.Votes) != 1 || r.Votes[0].SessionID != "session-"+r.ID {
			t.Fatalf("%s: wrong votes: %v", r.ID, r.Votes)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := loadRefs(cancelled, e.st.DB, records); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
}

func BenchmarkRecallAnchors(b *testing.B) {
	e := newAnchoredStore(b, 1000)
	q := RecallQuery{Files: []string{"store.go"}, Symbols: []string{"rule0213"}, Limit: 5}
	for b.Loop() {
		got, err := e.Ranked(b.Context(), q)
		if err != nil || len(got) != 5 || got[0].Record.ID != "rule0213" {
			b.Fatalf("got %d results, %v", len(got), err)
		}
	}
}

func TestRecallFiltersIncompatibleAnchorsBeforeLimit(t *testing.T) {
	e := newAnchoredStore(t, 80)
	got, err := e.Ranked(t.Context(), RecallQuery{
		Files: []string{"store.go"}, Limit: 1, NoRefExpansion: true,
		Accept: func(record *Record) bool {
			for _, r := range record.Refs {
				if r.Type == RefSymbol && r.Value == "rule0079" {
					return true
				}
			}
			return false
		},
	})
	if err != nil || len(got) != 1 || got[0].Record.ID != "rule0079" {
		t.Fatalf("compatible record lost to the result limit: %v, %v", resultIDs(got), err)
	}
}

func TestRecallUsageAndLedgerCommitAcrossBatches(t *testing.T) {
	ctx := t.Context()
	const count = 524
	e := newAnchoredStore(t, count)
	rs, err := e.Ranked(ctx, RecallQuery{Files: []string{"store.go"}, Limit: count})
	if err != nil || len(rs) != count {
		t.Fatalf("ranked %d: %v", len(rs), err)
	}
	if _, err := e.st.DB.Exec(`CREATE TRIGGER stop_usage BEFORE INSERT ON counters WHEN NEW.metric='recall_tokens_injected'
   BEGIN SELECT RAISE(FAIL,'accounting interrupted'); END`); err != nil {
		t.Fatal(err)
	}
	if err := e.NoteDisplayed(ctx, LookupDisplay, fullDisplays(rs)); err == nil {
		t.Fatal("expected accounting failure")
	}
	for _, want := range []int64{0, count} {
		if want > 0 {
			if _, err := e.st.DB.Exec(`DROP TRIGGER stop_usage`); err != nil {
				t.Fatal(err)
			}
			if err := e.NoteDisplayed(ctx, LookupDisplay, fullDisplays(rs)); err != nil {
				t.Fatal(err)
			}
		}
		var hits int64
		if err := e.st.DB.QueryRow(`SELECT sum(recall_count) FROM memories`).Scan(&hits); err != nil || hits != want {
			t.Fatalf("recalls=%d want %d, %v", hits, want, err)
		}
		if n, err := e.led.Get(ctx, "lifetime", "memories_recalled"); err != nil || n != want {
			t.Fatalf("accounted=%d want %d, %v", n, want, err)
		}
	}
}
