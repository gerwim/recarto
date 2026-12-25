package minilm

import (
	"context"
	"runtime"
	"sync"
	"sync/atomic"
)

const maxWorkers = 8

// EmbedBatch preserves input order. Empty, cancelled or unavailable
// embeddings have a nil slot, just as in Embed. The encoder's global
// semaphore also bounds concurrent batches from independent requests.
func (m *Model) EmbedBatch(ctx context.Context, texts []string) [][]float32 {
	out := make([][]float32, len(texts))
	if m == nil || len(texts) == 0 || ctx.Err() != nil {
		return out
	}
	// Jobs vary in length, so workers take the next free index when
	// ready. The caller also runs one worker, including single-item calls.
	var next atomic.Uint64
	work := func() {
		for ctx.Err() == nil {
			i := int(next.Add(1) - 1)
			if i >= len(texts) {
				return
			}
			out[i] = m.Embed(ctx, texts[i])
		}
	}
	var group sync.WaitGroup
	n := min(len(texts), maxWorkers, runtime.GOMAXPROCS(0))
	for range n - 1 {
		group.Go(work)
	}
	work()
	group.Wait()
	return out
}
