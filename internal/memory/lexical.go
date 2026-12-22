package memory

import (
	"context"
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/store"
)

// LexResult is one lexical match: a memory id and a normalized score in [0,1]
// (higher = more relevant).
type LexResult struct {
	ID    string
	Score float64
}

// Lexical is the swappable lexical-search backend. The default is FTS5; a
// Go-side inverted index is the documented fallback if FTS5 is unavailable
// (spec §15). Index/Delete run inside the caller's write transaction so the
// lexical index stays atomic with the memories row.
type Lexical interface {
	Index(ctx context.Context, c store.Conn, id, searchText string) error
	Delete(ctx context.Context, c store.Conn, id string) error
	Search(ctx context.Context, query string, kind Kind, limit int) ([]LexResult, error)
}

// ftsLexical is the FTS5-backed implementation over the memories_fts vtable.
type ftsLexical struct{ st *store.Store }

// NewFTSLexical returns the default FTS5 lexical backend.
func NewFTSLexical(st *store.Store) Lexical { return &ftsLexical{st: st} }

func (f *ftsLexical) Index(ctx context.Context, c store.Conn, id, searchText string) error {
	_, err := c.ExecContext(ctx,
		`INSERT INTO memories_fts(memory_id, search_text) VALUES (?, ?)`, id, searchText)
	return err
}

func (f *ftsLexical) Delete(ctx context.Context, c store.Conn, id string) error {
	_, err := c.ExecContext(ctx, `DELETE FROM memories_fts WHERE memory_id = ?`, id)
	return err
}

// The memory ID is an unindexed FTS column. Batch deletes so SQLite scans
// the FTS table once per page instead of once per memory.
func (e *Engine) deleteLexical(ctx context.Context, c store.Conn, ids []string) error {
	if _, ok := e.lex.(*ftsLexical); ok && len(ids) > 1 {
		return execIn(ctx, c, `DELETE FROM memories_fts WHERE memory_id IN (%s)`, ids)
	}
	for _, id := range ids {
		if err := e.lex.Delete(ctx, c, id); err != nil {
			return err
		}
	}
	return nil
}

// matchQuery builds a safe FTS5 MATCH expression: each query token is quoted
// and OR-combined, so arbitrary punctuation cannot trigger an FTS5 syntax error.
func matchQuery(query string) string {
	toks := memtext.Tokenize(query)
	if len(toks) == 0 {
		return ""
	}
	quoted := make([]string, len(toks))
	for i, t := range toks {
		quoted[i] = `"` + strings.ReplaceAll(t, `"`, `""`) + `"`
	}
	return strings.Join(quoted, " OR ")
}

func (f *ftsLexical) Search(ctx context.Context, query string, kind Kind, limit int) ([]LexResult, error) {
	m := matchQuery(query)
	if m == "" {
		return nil, nil
	}
	// A broad match from another kind must not consume part of a
	// filtered search's candidate window. The unfiltered index contains
	// active documents only and needs no join.
	stmt := `SELECT memory_id, bm25(memories_fts) AS score
             FROM memories_fts WHERE memories_fts MATCH ?`
	args := []any{m}
	if kind != "" {
		stmt += ` AND EXISTS (
            SELECT 1 FROM memories AS m
             WHERE m.id=memories_fts.memory_id AND m.status='active' AND m.kind=?
        )`
		args = append(args, kind)
	}
	// More negative BM25 scores are stronger. Stabilize ties across
	// rebuilds or imports that insert the same documents in a new order.
	stmt += ` ORDER BY score, memory_id LIMIT ?`
	rows, err := f.st.DB.QueryContext(ctx, stmt, append(args, limit)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var ids []string
	var raw []float64
	for rows.Next() {
		var id string
		var s float64
		if err := rows.Scan(&id, &s); err != nil {
			return nil, err
		}
		ids = append(ids, id)
		raw = append(raw, -s) // flip so higher = better
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return normalizeScores(ids, raw), nil
}

// normalizeScores min-max normalizes raw scores into [0,1]; if all scores are
// equal (or a single result), every result scores 1.0.
func normalizeScores(ids []string, raw []float64) []LexResult {
	out := make([]LexResult, len(ids))
	if len(ids) == 0 {
		return out
	}
	min, max := raw[0], raw[0]
	for _, v := range raw {
		if v < min {
			min = v
		}
		if v > max {
			max = v
		}
	}
	span := max - min
	for i := range ids {
		score := 1.0
		if span > 0 {
			score = (raw[i] - min) / span
		}
		out[i] = LexResult{ID: ids[i], Score: score}
	}
	return out
}
