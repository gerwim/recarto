package memory

import (
	"context"
	"runtime"
	"sync"

	"github.com/gerwim/recarto/internal/embedding/minilm"
)

// Bound the expensive pass independently of store size and request limits.
// Keep strong literal hits even when the static model missed an identifier.
const contextWindow = 24

func contextCandidates(lex []LexResult, sem *semanticHits) []string {
	ids := make([]string, 0, contextWindow)
	seen := make(map[string]bool, contextWindow)
	for _, hit := range lex[:min(len(lex), contextWindow/3)] {
		ids = append(ids, hit.ID)
		seen[hit.ID] = true
	}
	for _, id := range sem.ranked {
		if !seen[id] {
			ids = append(ids, id)
			if len(ids) == contextWindow {
				break
			}
		}
	}
	return ids
}

// Fetch text only for missing or stale contextual vectors, in one read.
// Uses the same active-note and edit guards as the first pass. Do the
// expensive work outside SQL transactions and never store the query.
func (e *Engine) contextScores(ctx context.Context, q RecallQuery, ids []string) map[string]float64 {
	if len(ids) == 0 || ctx.Err() != nil {
		return nil
	}
	model := minilm.Default()
	if model == nil {
		return nil
	}
	const query = `SELECT m.id,m.updated_at,v.context_vec,
              CASE WHEN v.memory_id IS NULL THEN m.title END,
              CASE WHEN v.memory_id IS NULL THEN m.body END,
              CASE WHEN v.memory_id IS NULL AND m.kind='bug' THEN m.extra ELSE '' END
        FROM memories AS m LEFT JOIN memory_vectors AS v
          ON v.memory_id=m.id AND v.source_at=m.updated_at
             AND v.context_model=? AND length(v.context_vec)=?
        WHERE m.status='active' AND (?='' OR m.kind=?) AND m.id IN (%s)`
	batch := newVectorBatch()
	if err := e.queryIn(ctx, query, ids, batch.scan, minilm.ModelID, 4*minilm.Dim, q.Kind, q.Kind); err != nil {
		return nil
	}
	vector := encodeContext(ctx, model, q.TaskHint, batch)
	if vector == nil || ctx.Err() != nil {
		return nil
	}
	if len(batch.stale) != 0 {
		// If another writer edited a note during inference, do not attach
		// its old vector to the new content, even with the same timestamp.
		const update = `UPDATE memory_vectors SET context_model=?, context_vec=?
			WHERE memory_id=? AND source_at=?
			  AND EXISTS (SELECT 1 FROM memories m WHERE m.id=memory_vectors.memory_id
			    AND m.updated_at=memory_vectors.source_at AND m.title=? AND m.body=?
			    AND CASE WHEN m.kind='bug' THEN m.extra ELSE '' END=? AND m.status='active')`
		// A temporary cache write failure leaves the rankings usable.
		_ = e.saveVectors(ctx, update, minilm.ModelID, batch.stale, batch.ready)
	}
	scores := make(map[string]float64, len(batch.ready))
	for id, v := range batch.ready {
		if len(v) == len(vector) {
			scores[id] = dotProduct(vector, v)
		}
	}
	return scores
}

// A warm search only encodes the question. On a cold search, workers
// share the query and missing notes without writing to a shared map.
func encodeContext(ctx context.Context, model *minilm.Model, task string, batch *vectorBatch) []float32 {
	if len(batch.stale) == 0 {
		return model.Embed(ctx, task)
	}
	inputs := make([]string, len(batch.stale)+1)
	inputs[0] = task
	for i, src := range batch.stale {
		inputs[i+1] = src.text()
	}
	outputs := make([][]float32, len(inputs))
	jobs := make(chan int, len(inputs))
	for i := range inputs {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(len(inputs), 4, runtime.GOMAXPROCS(0)) {
		workers.Go(func() {
			for i := range jobs {
				if ctx.Err() != nil {
					return
				}
				outputs[i] = model.Embed(ctx, inputs[i])
			}
		})
	}
	workers.Wait()
	for i, item := range batch.stale {
		batch.ready[item.id] = outputs[i+1]
	}
	return outputs[0]
}
