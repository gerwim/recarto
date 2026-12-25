package memory

import (
	"context"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/embedding/minilm"
	"github.com/gerwim/recarto/internal/store"
)

// Bound the expensive pass independently of store size and request limits.
// Keep strong literal hits even when the static model missed an identifier.
const (
	contextWindow        = 24
	longContextBodyBytes = 420
	contextChunkBytes    = 520
	contextChunkStride   = 360
	maxContextChunks     = 6
	tailBlendWeight      = 0.28
	contextChunkModelID  = minilm.ModelID + "/chunks-v1"
)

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

// Short notes keep the single-vector model ID and blob size; long notes
// store concatenated overlapping MiniLM chunk vectors so middle and tail
// paragraphs are indexed once without extra query-time transformer passes.
const contextVectorsSQL = `SELECT m.id,m.updated_at,v.context_vec,
              CASE WHEN v.memory_id IS NULL THEN m.title END,
              CASE WHEN v.memory_id IS NULL THEN m.body END,
              CASE WHEN v.memory_id IS NULL AND m.kind='bug' THEN m.extra ELSE '' END
        FROM memories AS m LEFT JOIN memory_vectors AS v
          ON v.memory_id=m.id AND v.source_at=m.updated_at
             AND CASE WHEN length(CAST(m.body AS BLOB))>=?
                      THEN v.context_model=? AND length(v.context_vec)>=? AND length(v.context_vec)%%?=0
                      ELSE v.context_model=? AND length(v.context_vec)=?
                 END
        WHERE likely(m.status='active') AND (?='' OR m.kind=?) AND m.id IN (%s)`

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
	batch := newVectorBatch()
	vecBytes := 4 * minilm.Dim
	if err := queryIn(ctx, e.st.DB, contextVectorsSQL, ids, batch.scan,
		longContextBodyBytes, contextChunkModelID, 2*vecBytes, vecBytes,
		minilm.ModelID, vecBytes, q.Kind, q.Kind); err != nil {
		return nil
	}
	vector := encodeContext(ctx, model, q.TaskHint, batch)
	if vector == nil || ctx.Err() != nil {
		return nil
	}
	if len(batch.stale) != 0 {
		// If another writer edited a note during inference, do not attach
		// its old vector to the new content, even with the same timestamp.
		// A temporary cache write failure leaves the rankings usable.
		_ = e.saveContextVectors(ctx, batch.stale, batch.ready)
	}
	scores := make(map[string]float64, len(batch.ready))
	for id, v := range batch.ready {
		if len(v) >= len(vector) && len(v)%len(vector) == 0 {
			scores[id] = bestChunkDot(vector, v)
		}
	}
	return scores
}

func (e *Engine) saveContextVectors(ctx context.Context, stale []vectorSource, vectors map[string][]float32) error {
	const update = `UPDATE memory_vectors SET context_model=?, context_vec=?
		WHERE memory_id=? AND source_at=?
		  AND EXISTS (SELECT 1 FROM memories m WHERE m.id=memory_vectors.memory_id
		    AND m.updated_at=memory_vectors.source_at AND m.title=? AND m.body=?
		    AND CASE WHEN m.kind='bug' THEN m.extra ELSE '' END=? AND m.status='active')`
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		stmt, err := c.PrepareContext(ctx, update)
		if err != nil {
			return err
		}
		defer func() { _ = stmt.Close() }()
		for _, item := range stale {
			modelID := minilm.ModelID
			if len(item.body) >= longContextBodyBytes {
				modelID = contextChunkModelID
			}
			if _, err := stmt.ExecContext(ctx, modelID, encodeVec(vectors[item.id]), item.id, item.updatedAt, item.title, item.body, item.bugExtra); err != nil {
				return err
			}
		}
		return nil
	})
}

func bestChunkDot(query, doc []float32) float64 {
	dim := len(query)
	lead := dotProduct(query, doc[:dim])
	tail := lead
	for off := dim; off+dim <= len(doc); off += dim {
		tail = max(tail, dotProduct(query, doc[off:off+dim]))
	}
	return lead + tailBlendWeight*(tail-lead)
}

func (v vectorSource) contextChunks() []string {
	lead := v.text()
	if len(v.body) < longContextBodyBytes {
		return []string{lead}
	}
	chunks := make([]string, 1, maxContextChunks)
	chunks[0] = lead
	prefix := v.title + "\n"
	for start := 260; start < len(v.body) && len(chunks) < maxContextChunks; start += contextChunkStride {
		lo := snapWordStart(v.body, start)
		hi := snapWordEnd(v.body, min(len(v.body), lo+contextChunkBytes))
		if hi <= lo {
			break
		}
		chunks = append(chunks, prefix+v.body[lo:hi])
		if hi >= len(v.body) {
			break
		}
	}
	return chunks
}

func snapWordStart(s string, pos int) int {
	for pos < len(s) && !utf8.RuneStart(s[pos]) {
		pos++
	}
	for i := pos; i > max(0, pos-48); i-- {
		if s[i-1] == ' ' || s[i-1] == '\n' || s[i-1] == '\t' {
			return i
		}
	}
	return pos
}

func snapWordEnd(s string, pos int) int {
	if pos >= len(s) {
		return len(s)
	}
	for pos < len(s) && !utf8.RuneStart(s[pos]) {
		pos++
	}
	for i := pos; i < min(len(s), pos+48); i++ {
		if s[i] == ' ' || s[i] == '\n' || s[i] == '\t' {
			return i
		}
	}
	return pos
}

// A warm search only encodes the question. On a cold search, workers
// share the query and missing notes without writing to a shared map.
func encodeContext(ctx context.Context, model *minilm.Model, task string, batch *vectorBatch) []float32 {
	if len(batch.stale) == 0 {
		return model.Embed(ctx, task)
	}
	inputs := make([]string, 1, len(batch.stale)*2+1)
	inputs[0] = task
	spans := make([][2]int, len(batch.stale))
	for i, src := range batch.stale {
		start := len(inputs)
		inputs = append(inputs, src.contextChunks()...)
		spans[i] = [2]int{start, len(inputs)}
	}
	outputs := model.EmbedBatch(ctx, inputs)
	for i, item := range batch.stale {
		lo, hi := spans[i][0], spans[i][1]
		if hi-lo == 1 {
			batch.ready[item.id] = outputs[lo]
			continue
		}
		var combined []float32
		for k := lo; k < hi; k++ {
			if len(outputs[k]) == minilm.Dim {
				combined = append(combined, outputs[k]...)
			}
		}
		batch.ready[item.id] = combined
	}
	return outputs[0]
}
