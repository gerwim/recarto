package memory

import (
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
)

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
