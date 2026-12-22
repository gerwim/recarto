package memory

import (
	"context"
	"database/sql"
	"encoding/binary"
	"math"
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/store"
)

// Keep one immutable snapshot per engine. The bundled 256-dimensional
// model uses at most 16 MiB of vector data here. Larger stores can still
// search every note, without retaining their vectors between requests.
const maxCachedVectors = 16 * 1024

type vectorSnapshot struct {
	revision int64
	model    string
	kind     Kind
	vectors  map[string][]float32
}

type vectorSource struct {
	id                    string
	updatedAt             int64
	title, body, bugExtra string
}

// Both encoders see the same fields. Put the diagnosis near the front
// so a long fix can't push it past the contextual model's token limit.
func (v vectorSource) text() string {
	if cause := memtext.Cause(v.bugExtra); cause != "" {
		text := v.title + "\n" + cause
		if v.body == v.title {
			return text
		}
		return text + "\n" + strings.TrimPrefix(v.body, v.title+" — ")
	}
	return v.title + "\n" + v.body
}

func (e *Engine) memoryVectors(ctx context.Context, kind Kind) (map[string][]float32, error) {
	return e.loadMemoryVectors(ctx, kind, true)
}

// A revision read before the scan also protects against edits made during
// the scan. A snapshot built across such an edit will be stale on arrival
// and cannot satisfy a later request. Read-only clustering never fills the
// persistent table or publishes a snapshot.
func (e *Engine) loadMemoryVectors(ctx context.Context, kind Kind, persist bool) (map[string][]float32, error) {
	model := e.emb.ID()
	var revision int64
	if persist {
		err := e.st.DB.QueryRowContext(ctx, `SELECT revision FROM memory_vector_state WHERE id=1`).Scan(&revision)
		if err != nil {
			return nil, err
		}
		if s := e.vectors.Load(); s != nil && s.revision == revision && s.kind == kind && s.model == model {
			return s.vectors, nil
		}
	}

	vectors, stale, err := e.scanVectors(ctx, kind, model)
	if err != nil {
		return nil, err
	}
	for _, item := range stale {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if vec := e.emb.Embed(item.text()); len(vec) > 0 {
			vectors[item.id] = vec
		}
	}
	if !persist {
		return vectors, nil
	}
	if len(stale) > 0 {
		// A temporary write failure should neither block this query nor
		// prevent the next one from retrying the backfill.
		if err := e.persistVectors(ctx, model, stale, vectors); err != nil {
			return vectors, nil
		}
	}
	if len(vectors) <= maxCachedVectors {
		e.vectors.Store(&vectorSnapshot{revision: revision, model: model, kind: kind, vectors: vectors})
	} else {
		e.vectors.Store(nil)
	}
	return vectors, nil
}

// Load title and body only when the stored vector cannot be reused. A
// zero-length blob records a document the model could not embed. Decode
// the driver's raw bytes before advancing to the next row.
func (e *Engine) scanVectors(ctx context.Context, kind Kind, model string) (map[string][]float32, []vectorSource, error) {
	query := `SELECT m.id,m.updated_at,v.vec,
              CASE WHEN v.memory_id IS NULL THEN m.title END,
              CASE WHEN v.memory_id IS NULL THEN m.body END,
              CASE WHEN v.memory_id IS NULL AND m.kind='bug' THEN m.extra ELSE '' END
        FROM memories AS m LEFT JOIN memory_vectors AS v
          ON v.memory_id=m.id AND v.model=? AND v.source_at=m.updated_at
             AND length(v.vec)%4=0
        WHERE m.status='active'`
	args := []any{model}
	if kind != "" {
		query += ` AND m.kind=?`
		args = append(args, kind)
	}
	rows, err := e.st.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = rows.Close() }()
	set := newVectorBatch()
	if err := set.scan(rows); err != nil {
		return nil, nil, err
	}
	return set.ready, set.stale, nil
}

type vectorBatch struct {
	ready map[string][]float32
	stale []vectorSource
}

func newVectorBatch() *vectorBatch { return &vectorBatch{ready: make(map[string][]float32)} }

func (v *vectorBatch) scan(rows *sql.Rows) error {
	var raw sql.RawBytes
	var title, body sql.NullString
	var bugExtra string
	var id string
	var updatedAt int64
	for rows.Next() {
		if err := rows.Scan(&id, &updatedAt, &raw, &title, &body, &bugExtra); err != nil {
			return err
		}
		if title.Valid {
			v.stale = append(v.stale, vectorSource{id: id, updatedAt: updatedAt, title: title.String, body: body.String, bugExtra: bugExtra})
		} else if vec := decodeVec(raw); vec != nil {
			v.ready[id] = vec
		}
	}
	return rows.Err()
}

func (e *Engine) persistVectors(ctx context.Context, model string, stale []vectorSource, vectors map[string][]float32) error {
	const insert = `
            INSERT INTO memory_vectors(memory_id, model, source_at, vec)
            SELECT id, ?, updated_at, ? FROM memories
             WHERE id=? AND updated_at=? AND title=? AND body=? AND status='active'
               AND CASE WHEN kind='bug' THEN extra ELSE '' END=?
            ON CONFLICT(memory_id) DO UPDATE SET
              model=excluded.model, source_at=excluded.source_at, vec=excluded.vec`
	return e.saveVectors(ctx, insert, model, stale, vectors)
}

func (e *Engine) saveVectors(ctx context.Context, query, model string, stale []vectorSource, vectors map[string][]float32) error {
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		stmt, err := c.PrepareContext(ctx, query)
		if err != nil {
			return err
		}
		defer func() { _ = stmt.Close() }()
		for _, item := range stale {
			_, err := stmt.ExecContext(ctx, model, encodeVec(vectors[item.id]), item.id, item.updatedAt, item.title, item.body, item.bugExtra)
			if err != nil {
				return err
			}
		}
		return nil
	})
}

func encodeVec(vec []float32) []byte {
	if len(vec) == 0 {
		return []byte{}
	}
	out := make([]byte, len(vec)*4)
	for i, x := range vec {
		binary.LittleEndian.PutUint32(out[i*4:], math.Float32bits(x))
	}
	return out
}

func decodeVec(data []byte) []float32 {
	if len(data) == 0 || len(data)%4 != 0 {
		return nil
	}
	out := make([]float32, len(data)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
	}
	return out
}
