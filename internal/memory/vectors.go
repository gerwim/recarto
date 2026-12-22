package memory

import (
	"context"
	"database/sql"
	"encoding/binary"
	"maps"
	"math"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/store"
)

// Keep one immutable snapshot per engine. The bundled 256-dimensional
// model uses at most 16 MiB of vector data here. Larger stores read the
// remaining IDs from the same revision on each lookup.
const maxCachedVectors = 16 * 1024

type vectorSnapshot struct {
	revision int64
	model    string
	kind     Kind
	vectors  map[string][]float32
	through  string // last cached ID, empty when the snapshot covers every vector
}

// A stable prefix lets SQLite seek past cached notes. Copy only the map
// entries retained by the engine, sharing the immutable vector data.
func (s *vectorSnapshot) retain(vectors map[string][]float32) {
	if len(vectors) <= maxCachedVectors {
		s.vectors = vectors
		return
	}
	ids := slices.Sorted(maps.Keys(vectors))
	s.through = ids[maxCachedVectors-1]
	s.vectors = make(map[string][]float32, maxCachedVectors)
	for _, id := range ids[:maxCachedVectors] {
		s.vectors[id] = vectors[id]
	}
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

// Read the revision and any uncached rows in a single snapshot. Release
// the transaction before embedding or backfilling. A concurrent edit then
// prevents reuse of these vectors on the next lookup.
func (e *Engine) loadMemoryVectors(ctx context.Context, kind Kind, persist bool) (map[string][]float32, error) {
	next := vectorSnapshot{model: e.emb.ID(), kind: kind}
	var cached *vectorSnapshot
	var batch *vectorBatch
	err := e.st.ReadTx(ctx, func(db store.Conn) error {
		if persist {
			err := db.QueryRowContext(ctx, `SELECT revision FROM memory_vector_state WHERE id=1`).Scan(&next.revision)
			if err != nil {
				return err
			}
			if s := e.vectors.Load(); s != nil && s.revision == next.revision && s.kind == kind && s.model == next.model {
				cached = s
				if s.through == "" {
					return nil
				}
			}
		}
		after := ""
		if cached != nil {
			after = cached.through
		}
		var err error
		batch, err = scanVectors(ctx, db, kind, next.model, after)
		return err
	})
	if err != nil {
		return nil, err
	}
	if batch == nil {
		return cached.vectors, nil
	}
	vectors, stale := batch.ready, batch.stale
	if cached != nil {
		// Never append a request's tail to a shared snapshot.
		combined := make(map[string][]float32, len(vectors)+len(cached.vectors))
		maps.Copy(combined, cached.vectors)
		maps.Copy(combined, vectors)
		vectors = combined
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
		if err := e.persistVectors(ctx, next.model, stale, vectors); err != nil {
			return vectors, nil
		}
	}
	if cached == nil {
		next.retain(vectors)
		e.vectors.Store(&next)
	}
	return vectors, nil
}

// Load title and body only when the stored vector cannot be reused. A
// zero-length blob records a document the model could not embed. Decode
// the driver's raw bytes before advancing to the next row.
func scanVectors(ctx context.Context, db store.Conn, kind Kind, model, after string) (*vectorBatch, error) {
	query := `SELECT m.id,m.updated_at,v.vec,
              CASE WHEN v.memory_id IS NULL THEN m.title END,
              CASE WHEN v.memory_id IS NULL THEN m.body END,
              CASE WHEN v.memory_id IS NULL AND m.kind='bug' THEN m.extra ELSE '' END
        FROM memories AS m LEFT JOIN memory_vectors AS v
          ON v.memory_id=m.id AND v.model=? AND v.source_at=m.updated_at
             AND length(v.vec)%4=0
        WHERE `
	args := []any{model}
	status, category := "m.status='active'", "m.kind=?"
	if after != "" {
		// Prefer a range seek on the ID. Otherwise the planner can
		// visit every cached note via the status or kind index.
		query += `m.id>? AND `
		args = append(args, after)
		status, category = "likely("+status+")", "likely("+category+")"
	}
	query += status
	if kind != "" {
		query += " AND " + category
		args = append(args, kind)
	}
	rows, err := db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	set := newVectorBatch()
	if err := set.scan(rows); err != nil {
		return nil, err
	}
	return set, nil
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
