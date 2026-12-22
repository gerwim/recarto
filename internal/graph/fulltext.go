package graph

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

func (e *Engine) hasLanguage(ctx context.Context, worktree, lang string) (bool, error) {
	var present bool
	err := e.st.DB.QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM files WHERE worktree=? AND language=?)`,
		worktree, lang).Scan(&present)
	return present, err
}

type textQuery struct {
	table    string // a fixed FTS table name supplied by the search pass
	match    string
	files    []string
	describe bool // include and weight declaration, path and documentation
}

type conceptHit struct {
	priority                             int
	result                               SearchResult
	start, end                           uint
	declaration, location, documentation string
}

// ftsPass runs a name-only pass for rank fusion. Descriptive terms in the
// stemmed table participate only in natural-language retrieval.
func (e *Engine) ftsPass(ctx context.Context, table, match, worktree, kind, lang string, limit int) ([]SearchResult, error) {
	if table == "nodes_fts_stem" {
		match = "{name qualified_name} : (" + match + ")"
	}
	hits, err := e.textHits(ctx, worktree, textQuery{table: table, match: match}, kind, lang, limit)
	if err != nil {
		return nil, err
	}
	out := make([]SearchResult, len(hits))
	for i := range hits {
		out[i] = hits[i].result
	}
	return out, nil
}

func (q textQuery) statement(worktree, kind, lang string) (string, []any) {
	var query string
	var args []any
	if len(q.files) > 0 {
		// Restrict the FTS scan by rowid, then verify actual file membership
		// because reindexed files can be interleaved within these bounds.
		query = `WITH targets AS MATERIALIZED (
    SELECT id FROM files WHERE worktree=? AND path IN (` + strings.Repeat("?,", len(q.files)-1) + `?)
), bounds AS MATERIALIZED (
    SELECT min(m.fts_rowid) AS lo, max(m.fts_rowid) AS hi
      FROM nodes n JOIN node_fts_rows m ON m.node_id=n.id
     WHERE n.file_id IN (SELECT id FROM targets)
)`
		args = append(args, worktree)
		for _, file := range q.files {
			args = append(args, file)
		}
	}
	query += `
SELECT n.id, n.name, n.qualified_name, n.kind, f.language, f.path, n.start_line,
       n.start_byte, n.end_byte, f.content_hash, n.is_test, n.signature, t.rank`
	if q.describe {
		query += `, coalesce(t.declaration,''), coalesce(t.location,''), coalesce(t.documentation,'')`
	}
	query += `
  FROM ` + q.table + ` t
  JOIN nodes n ON n.id = t.node_id
  JOIN files f ON f.id = n.file_id
 WHERE ` + q.table + ` MATCH ? AND f.worktree = ?`
	args = append(args, q.match, worktree)
	if q.describe {
		// Names carry the most weight. Documentation is stronger evidence
		// than a term in the file path or in the rest of the declaration.
		query += " AND t.rank MATCH 'bm25(0,4,1,0.65,0.5,1.3)'"
	}
	if len(q.files) > 0 {
		query += `
   AND t.rowid BETWEEN (SELECT lo FROM bounds) AND (SELECT hi FROM bounds)
   AND n.file_id IN (SELECT id FROM targets)`
	}
	if kind != "" {
		query += " AND n.kind = ?"
		args = append(args, kind)
	}
	if lang != "" {
		query += " AND f.language = ?"
		args = append(args, lang)
	}
	return query + " ORDER BY t.rank", args
}

// Ordering only by the FTS5 rank lets SQLite return the best rows without
// sorting the entire join. Read through the last tie and resolve those ties
// by source position in Go, independently of FTS insertion order.
func (e *Engine) textHits(ctx context.Context, worktree string, q textQuery, kind, lang string, window int) ([]conceptHit, error) {
	if window <= 0 {
		return nil, nil
	}
	query, args := q.statement(worktree, kind, lang)
	var hits []conceptHit
	err := store.ReadRows(ctx, e.st.DB, query, func(rows *sql.Rows) error {
		var h conceptHit
		r := &h.result
		dest := []any{&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path, &r.Line,
			&h.start, &h.end, &r.fileHash, &r.isTest, &r.Signature, &r.Score}
		if q.describe {
			dest = append(dest, &h.declaration, &h.location, &h.documentation)
		}
		for rows.Next() {
			if err := rows.Scan(dest...); err != nil {
				return err
			}
			r.Score = -r.Score // SQLite BM25 assigns lower scores to better matches.
			if len(hits) >= window && r.Score < hits[window-1].result.Score {
				break
			}
			hits = append(hits, h)
			if len(hits)/2 >= window {
				hits = trimTextHits(hits, window)
			}
		}
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}
	return trimTextHits(hits, window), nil
}

func trimTextHits(hits []conceptHit, window int) []conceptHit {
	// Keep in sync with ORDER BY f.path, nodeOrderSQL.
	slices.SortFunc(hits, func(a, b conceptHit) int {
		return cmp.Or(cmp.Compare(b.result.Score, a.result.Score),
			strings.Compare(a.result.Path, b.result.Path), cmp.Compare(a.start, b.start),
			cmp.Compare(b.end, a.end), strings.Compare(a.result.Kind, b.result.Kind),
			strings.Compare(a.result.QualifiedName, b.result.QualifiedName),
			strings.Compare(a.result.NodeID, b.result.NodeID))
	})
	return hits[:min(len(hits), window)]
}
