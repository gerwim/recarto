package memory

import (
	"math"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
)

func TestFutureTimestampCannotOverpowerRelevantMemory(t *testing.T) {
	const now int64 = 1_700_000_000_000
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(now)))
	score := func(at int64, rank float64) RecallResult {
		t.Helper()
		r := &Record{Kind: KindLearning, Confidence: 1, UpdatedAt: at}
		hit, err := e.scoreRecord(t.Context(), RecallQuery{}, r, now, textRank{semantic: rank}, 0, true)
		if err != nil {
			t.Fatal(err)
		}
		return hit
	}
	current := score(now, .25)
	for _, future := range []int64{now + 1, now + 365*24*60*60*1000, math.MaxInt64} {
		other := score(future, .10)
		if other.Signals["recency"] != 1 || !(current.Score > other.Score) {
			t.Errorf("date %d outweighed relevance: %+v", future, other)
		}
	}
	if got := recency(now, now-int64(recencyScaleMs)); got != math.Exp(-1) {
		t.Errorf("recency changed for an older record: %g", got)
	}
	if recency(math.MaxInt64, math.MinInt64) != 0 {
		t.Error("an ancient timestamp appeared current")
	}
}

func TestRecallFloorDoesNotCreditRejectedTextMatches(t *testing.T) {
	e := newTestEngine(t, clock.NewFake(time.UnixMilli(1700000000000)))
	e.floor = true
	// Every text is retrieved, but none has enough semantic similarity
	// to pass the floor. A structural match still brings in the pin.
	e.SetEmbedder(&countingEmbedder{id: "weak", vec: []float32{.1, 0}})
	ctx := t.Context()
	for _, r := range []NewMemory{
		{Kind: KindDoNotRepeat, Pinned: true, Title: "Catalog", Body: "Shelve the botanical specimens by genus"},
		{Kind: KindLearning, Title: "Batch operations", Body: "Acquire the lease before settling", Refs: []Ref{{Type: RefSymbol, Value: "Settle"}}},
	} {
		if _, _, _, err := e.Record(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	got, err := e.Ranked(ctx, RecallQuery{TaskHint: "diagnose a dropped radio transmission", Symbols: []string{"Settle"}})
	if err != nil || len(got) != 2 || !got[0].Record.Pinned {
		t.Fatalf("expected a pin and a structural match: %v, %v", resultIDs(got), err)
	}
	if got[0].Signals["semantic"] != 0 || got[0].Signals["lexical"] != 0 {
		t.Errorf("a pin rejected by the floor retained text evidence: %v", got[0].Signals)
	}
	if got[1].Signals["structural"] == 0 {
		t.Errorf("lost structural evidence: %v", got[1].Signals)
	}
}
