package graph

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/gerwim/recarto/internal/embedding/minilm"
)

func TestQuestionDescription(t *testing.T) {
	h := &conceptHit{
		result:        SearchResult{QualifiedName: "Driver.CloseIdleConnections"},
		location:      "http transport",
		documentation: "release unused connections after the configured delay and return to the caller hidden",
	}
	if got, want := questionDocument(h), "driver close idle connections http transport. release unused connections after the configured delay and return to the caller"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRankQuestionRespectsWindowAndCancellation(t *testing.T) {
	e := newTestEngine(t)
	q := parseConcept("How do we close idle network connections?")
	hits := make([]*conceptHit, questionWindow+1)
	for i := range hits {
		hits[i] = &conceptHit{result: SearchResult{QualifiedName: fmt.Sprintf("FormatReport%d", i), Kind: "function"}}
	}
	relevant := &conceptHit{
		result:        SearchResult{QualifiedName: "Transport.CloseIdleConnections", Kind: "method"},
		location:      "network http",
		documentation: "stop unused network connections",
	}
	hits[1] = relevant
	tail := hits[questionWindow]
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := e.rankQuestion(ctx, q, hits); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	if err := e.rankQuestion(t.Context(), q, hits); err != nil {
		t.Fatal(err)
	}
	if hits[0] != relevant || hits[questionWindow] != tail || tail.result.Score != 0 {
		t.Errorf("best=%s tail=%+v", hits[0].result.QualifiedName, tail)
	}
}

func TestDescriptionCacheChecksAllInputAndNeverStoresQuestions(t *testing.T) {
	var cache descriptionCache
	const task = "Which messages are sent on startup?"
	h := &conceptHit{result: SearchResult{QualifiedName: "Publish"}, location: "chat"}
	encode := func() []float32 {
		_, docs := cache.encode(t.Context(), minilm.Default(), task, []*conceptHit{h}, questionDocument)
		return docs[0]
	}
	first, second := encode(), encode()
	if len(first) != minilm.Dim || &first[0] != &second[0] {
		t.Fatal("document vector not reused")
	}
	key := sha256.Sum256([]byte(task))
	if cache.lookup(key) != nil {
		t.Fatal("stored the request in the description cache")
	}
	h.documentation = "announce a new chat server to subscribers"
	if slices.Equal(first, encode()) {
		t.Fatal("comment edit reused stale evidence")
	}
}

func TestDescriptionBatchPreservesPositions(t *testing.T) {
	var cache descriptionCache
	m := minilm.Default()
	batch := []rankingText{
		{text: "how does the application open stored files"},
		{text: "open local file", declaration: true},
		{text: "pending writes"},
		{text: "open shared folder", declaration: true},
		{text: ""},
	}
	cache.encodeBatch(t.Context(), m, batch[3:4])
	for i, body := range []string{"buffered write", "synchronize shared copy"} {
		batch[2].text = body
		got := cache.encodeBatch(t.Context(), m, batch)
		for j, item := range batch {
			if !slices.Equal(got[j], m.Embed(t.Context(), item.text)) {
				t.Fatalf("batch %d at %d: unexpected vector", i, j)
			}
			if cached := cache.lookup(sha256.Sum256([]byte(item.text))); (cached != nil) != item.declaration {
				t.Errorf("batch %d at %d: cached=%v want %v", i, j, cached != nil, item.declaration)
			}
		}
	}
}

func TestDescriptionCacheUsesAlternateSlots(t *testing.T) {
	var cache descriptionCache
	// All rows prefer the same slots. Fill them and force an eviction.
	var key [sha256.Size]byte
	for j := range descriptionSlots {
		key[2*j] = byte(j)
	}
	tag := 2 * descriptionSlots
	for i := range descriptionSlots + 1 {
		key[tag] = byte(i)
		cache.remember(&encodedDescription{key, []float32{float32(i)}})
	}
	key[tag] = 0
	if got := cache.lookup(key); got != nil {
		t.Fatalf("reused a vector for the evicted key: %v", got)
	}
	for i := 1; i <= descriptionSlots; i++ {
		key[tag] = byte(i)
		if got := cache.lookup(key); len(got) != 1 || got[0] != float32(i) {
			t.Fatalf("entry %d: %v", i, got)
		}
	}
}

func TestConcurrentDescriptionCacheCollisions(t *testing.T) {
	var cache descriptionCache
	// Two distinct descriptions deliberately prefer the same first slot.
	var slot [descriptionBuckets]*conceptHit
	var pair []*conceptHit
	for i := range descriptionBuckets + 1 {
		h := &conceptHit{result: SearchResult{QualifiedName: fmt.Sprintf("ComputeDuration%d", i+100)}}
		key := sha256.Sum256([]byte(questionDocument(h)))
		first := descriptionSlot(key, 0)
		if a := slot[first]; a != nil {
			pair = []*conceptHit{a, h}
			break
		}
		slot[first] = h
	}
	model := minilm.Default()
	var wg sync.WaitGroup
	for _, h := range pair {
		want := model.Embed(t.Context(), questionDocument(h))
		wg.Go(func() {
			for range 3 {
				_, docs := cache.encode(t.Context(), model, "duration", []*conceptHit{h}, questionDocument)
				if !slices.Equal(docs[0], want) {
					t.Error("another document's vector was reused")
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkQuestionWindow(b *testing.B) {
	for _, cold := range []bool{false, true} {
		name := "warm"
		if cold {
			name = "cold"
		}
		b.Run(name, func(b *testing.B) {
			var cache descriptionCache
			const q = "Which function evicts expired sessions from the cache?"
			hits := make([]*conceptHit, questionWindow)
			for i := range hits {
				hits[i] = &conceptHit{
					result:        SearchResult{QualifiedName: fmt.Sprintf("RemoveExpiredSession%d", i+10)},
					location:      "internal session store",
					documentation: strings.Repeat("evict old keys ", 4),
				}
			}
			model := minilm.Default()
			b.ReportAllocs()
			for b.Loop() {
				if cold {
					for i := range cache {
						cache[i].Store(nil)
					}
				}
				cache.encode(b.Context(), model, q, hits, questionDocument)
			}
		})
	}
}
