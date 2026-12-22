package graph

import (
	"cmp"
	"context"
	"os"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/terms"
)

// A small retrieval window bounds reranking for ordinary result pages.
// Explicitly larger requests can retrieve up to their requested limit.
const (
	maxConceptTerms = 12
	conceptWindow   = 128
)

type conceptQuery struct {
	words    []string
	files    []string
	question bool
}

func parseConcept(query string) conceptQuery {
	var q conceptQuery
	words := searchWords(query, 96)
	q.question = len(words) >= 5 || strings.Contains(query, "?")
	for _, w := range words {
		if terms.IsPromptWord(w) {
			continue
		}
		q.words = append(q.words, w)
		if len(q.words) == maxConceptTerms {
			break
		}
	}
	return q
}

type conceptHit struct {
	result                               SearchResult
	start                                uint
	declaration, location, documentation string
}

// SearchInFiles ranks definitions for an explicit task inside its named
// paths. Strip the paths first so a filename cannot make every declaration
// in the file look relevant. An empty result lets the caller fall back to
// a short outline when the request contains only a path.
func (e *Engine) SearchInFiles(ctx context.Context, worktree, task string, files []string, limit int) ([]SearchResult, error) {
	if len(files) == 0 || limit <= 0 {
		return nil, nil
	}
	task = strings.ReplaceAll(task, `\`, "/")
	for _, file := range files {
		task = strings.ReplaceAll(task, file, " ")
	}
	q := parseConcept(task)
	q.files = files
	hits, err := e.conceptSearch(ctx, worktree, q, "", "", limit)
	if err != nil {
		return nil, err
	}
	return dedupBySymbol(demoteNamespaces(hits), limit), nil
}

// Names are the strongest signal. A file path can disambiguate a short
// method name but contributes less than words in its documentation.
func (e *Engine) conceptHits(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]conceptHit, error) {
	query := `
SELECT n.id, n.name, n.qualified_name, n.kind, f.language, f.path, n.start_line,
       n.start_byte, f.content_hash, n.signature, coalesce(t.declaration,''), coalesce(t.location,''),
       coalesce(t.documentation,''), t.rank
  FROM nodes_fts_stem t
  JOIN nodes n ON n.id = t.node_id
  JOIN files f ON f.id = n.file_id
 WHERE nodes_fts_stem MATCH ? AND f.worktree = ?
   AND t.rank MATCH 'bm25(0,4,1,0.65,0.5,1.3)'`
	args := []any{orMatch(withSynonyms(q.words)), worktree}
	if kind != "" {
		query += " AND n.kind = ?"
		args = append(args, kind)
	}
	if lang != "" {
		query += " AND f.language = ?"
		args = append(args, lang)
	}
	if len(q.files) > 0 {
		// New files are indexed together, so their FTS row IDs are usually
		// contiguous. Give the full-text cursor bounds to avoid walking all
		// matches for common words. Edits can create gaps, so still check
		// the owner of every row. The range is only an optimization.
		query = `WITH targets AS MATERIALIZED (
    SELECT id FROM files WHERE worktree=? AND path IN (` + strings.Repeat("?,", len(q.files)-1) + `?)
), bounds AS MATERIALIZED (
    SELECT min(m.fts_rowid) AS lo, max(m.fts_rowid) AS hi
      FROM nodes n JOIN node_fts_rows m ON m.node_id=n.id
     WHERE n.file_id IN (SELECT id FROM targets)
)` + query + `
   AND t.rowid BETWEEN (SELECT lo FROM bounds) AND (SELECT hi FROM bounds)
   AND n.file_id IN (SELECT id FROM targets)`
		scope := []any{worktree}
		for _, file := range q.files {
			scope = append(scope, file)
		}
		args = append(scope, args...)
	}
	// ORDER BY rank lets SQLite walk its ranked full-text cursor and
	// join only the hits we consume. Secondary SQL keys would force a
	// join and sort of every row matching even one common word.
	query += " ORDER BY t.rank"
	window := max(limit, conceptWindow)
	rows, err := e.st.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var hits []conceptHit
	for rows.Next() {
		var h conceptHit
		r := &h.result
		if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path, &r.Line,
			&h.start, &r.fileHash, &r.Signature, &h.declaration, &h.location, &h.documentation, &r.Score); err != nil {
			return nil, err
		}
		r.Score = -r.Score
		// Insertion order can change on reindex. Include ties at the
		// boundary and retain the same first window by source position.
		if len(hits) >= window && r.Score < hits[window-1].result.Score {
			break
		}
		hits = append(hits, h)
		if len(hits)/2 >= window {
			hits = trimConceptHits(hits, window)
		}
	}
	return trimConceptHits(hits, window), rows.Err()
}

func trimConceptHits(hits []conceptHit, window int) []conceptHit {
	slices.SortFunc(hits, func(a, b conceptHit) int {
		return cmp.Or(cmp.Compare(b.result.Score, a.result.Score),
			strings.Compare(a.result.Path, b.result.Path), cmp.Compare(a.start, b.start),
			strings.Compare(a.result.Kind, b.result.Kind),
			strings.Compare(a.result.QualifiedName, b.result.QualifiedName))
	})
	return hits[:min(len(hits), window)]
}

func (e *Engine) conceptSearch(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]SearchResult, error) {
	if len(q.words) == 0 {
		return nil, nil
	}
	hits, err := e.conceptHits(ctx, worktree, q, kind, lang, limit)
	if err != nil || len(hits) == 0 {
		return nil, err
	}
	var model *embedding.Model
	if os.Getenv("RECARTO_SEMANTIC") != "0" {
		model = embedding.Default()
	}
	ranker := newConceptRanker(q, model)
	best := hits[0].result.Score
	out := make([]SearchResult, 0, len(hits))
	convincing := false
	for i := range hits {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		h := &hits[i]
		rank := ranker.score(h, best)
		if rank.evidence != irrelevant {
			convincing = convincing || rank.evidence == strongMatch
			h.result.Score = rank.score
			out = append(out, h.result)
		}
	}
	// A partial match can help explain a strong one. A page made up
	// entirely of weak guesses wastes the agent's context.
	if !convincing {
		return nil, nil
	}
	slices.SortStableFunc(out, func(a, b SearchResult) int { return cmp.Compare(b.Score, a.Score) })
	return out, nil
}
