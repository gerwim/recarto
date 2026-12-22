package graph

import (
	"fmt"
	"testing"
)

func TestRecordSnippetsKeepsCountersTogether(t *testing.T) {
	a, b := newTestEngine(t), newTestEngine(t)
	ctx := t.Context()
	batch := []SnippetUsage{
		{ledger: a.led, path: "one.go", file: 200, body: 50},
		{ledger: a.led, path: "one.go", file: 200, body: 10},
		{ledger: a.led, path: "two.go", file: 80, body: 82},
		{ledger: b.led, path: "one.go", file: 30, body: 10},
		{},
	}
	if _, err := a.st.DB.Exec(`CREATE TRIGGER reject_usage BEFORE INSERT ON counters
		WHEN new.metric='graph_queries' BEGIN SELECT RAISE(ABORT,'usage failure'); END`); err != nil {
		t.Fatal(err)
	}
	check := func(e *Engine, queries, tokens int64) {
		t.Helper()
		for metric, want := range map[string]int64{"graph_queries": queries, "graph_tokens_saved": tokens} {
			got, err := e.led.Get(ctx, "lifetime", metric)
			if err != nil || got != want {
				t.Errorf("%s = %d, %v, want %d", metric, got, err, want)
			}
		}
	}
	RecordSnippets(ctx, batch...)
	check(a, 0, 0)
	check(b, 1, 20)
	if _, err := a.st.DB.Exec("DROP TRIGGER reject_usage"); err != nil {
		t.Fatal(err)
	}
	RecordSnippets(ctx, batch...)
	check(a, 2, 140)
	check(b, 2, 40)
}

func BenchmarkRecordSnippets(b *testing.B) {
	e := newTestEngine(b)
	for _, n := range []int{1, 10} {
		b.Run(fmt.Sprintf("%d-files", n), func(b *testing.B) {
			var batch []SnippetUsage
			for i := range n {
				batch = append(batch, SnippetUsage{ledger: e.led, path: fmt.Sprintf("worker%d.go", i), file: 1500, body: 120})
			}
			b.ReportAllocs()
			for b.Loop() {
				RecordSnippets(b.Context(), batch...)
			}
		})
	}
}
