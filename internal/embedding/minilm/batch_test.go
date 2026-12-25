//go:build cgo

package minilm

import (
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBatchBoundaries(t *testing.T) {
	m := Default()
	texts := []string{
		"clock", "", " ", "load two fields", strings.Repeat("status ", limit-4),
		"a clock", "look up a note", strings.Repeat("request ", limit+12),
	}
	for i := range 19 {
		texts = append(texts, strings.Repeat("mode ", 1+i%4)+strings.Repeat("delete ", i)+"before")
	}
	texts = append(texts, texts[0])
	got := m.EmbedBatch(t.Context(), texts)
	if len(got) != len(texts) {
		t.Fatalf("got %d outputs for %d inputs", len(got), len(texts))
	}
	for i, text := range texts {
		one := m.Embed(t.Context(), text)
		if (got[i] == nil) != (one == nil) || len(got[i]) != len(one) {
			t.Fatalf("input %d has %d values, want %d", i, len(got[i]), len(one))
		}
		for j, x := range one {
			if math.Float32bits(got[i][j]) != math.Float32bits(x) {
				t.Fatalf("input %d, dimension %d changed", i, j)
			}
		}
	}
	// Even identical inputs need independently owned results.
	got[0][0]++
	if got[0][0] == got[len(got)-1][0] {
		t.Fatal("two results share storage")
	}
}

func TestBatchConcurrent(t *testing.T) {
	m := Default()
	query := "when is the connection refreshed?"
	want := m.Embed(t.Context(), query)
	var group sync.WaitGroup
	for i := range maxWorkers + 1 {
		group.Go(func() {
			texts := []string{"find", strings.Repeat("request ", i+1), "write", "", query, "remove", "cancel"}
			got := m.EmbedBatch(t.Context(), texts)
			if !slices.Equal(got[4], want) || got[3] != nil {
				t.Error("unrelated inputs affected a concurrent batch")
			}
		})
	}
	group.Wait()
}

func TestBatchCancelWhileBusy(t *testing.T) {
	for range cap(slots) {
		slots <- struct{}{}
	}
	defer func() {
		for range cap(slots) {
			<-slots
		}
	}()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	got := Default().EmbedBatch(ctx, []string{"busy", "other", "work", "pending", "request"})
	if ctx.Err() == nil {
		t.Fatal("batch did not wait for a free slot")
	}
	for _, v := range got {
		if v != nil {
			t.Fatal("a cancelled batch returned a vector")
		}
	}
}

func BenchmarkEmbedBatch(b *testing.B) {
	m := Default()
	for _, n := range []int{8, 16, 32} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			texts := make([]string, n)
			for i := range texts {
				texts[i] = strings.Repeat("mode ", 1+(i*17)%32) + "look up the configuration"
			}
			b.ReportAllocs()
			for b.Loop() {
				m.EmbedBatch(b.Context(), texts)
			}
		})
	}
}
