package graph

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// The unit in the source index is a file. Limit each query word's
// posting list, then narrow the files before looking up any symbols.
const (
	maxTermFiles   = 4096
	maxSourceFiles = 24
)

type sourceCandidate struct {
	path, hash string
	size       int
	score      float64
}

func sourceWordQuery(word string) string {
	tag := func(w string) string { return strconv.FormatUint(uint64(wordFingerprint(w)), 36) }
	tags := []string{tag(word)}
	for _, alias := range codeAliases(word) {
		tags = append(tags, tag(alias))
	}
	return "(" + strings.Join(tags, " OR ") + ")"
}

// Use the contentless index alone for single-checkout searches. If
// another worktree shares this store, apply the scope before counting
// matches so unrelated files can't turn a rare word into a common one.
func sourcePostings(ctx context.Context, c store.Conn, wt, lang string) (func(string) ([]int64, error), error) {
	var shared bool
	if err := c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM files WHERE worktree<?)
     OR EXISTS(SELECT 1 FROM files WHERE worktree>?)`, wt, wt).Scan(&shared); err != nil {
		return nil, err
	}
	query := `SELECT rowid FROM source_fts WHERE source_fts MATCH ? LIMIT ?`
	args := []any{nil, maxTermFiles + 1}
	if shared || lang != "" {
		query = `SELECT t.rowid FROM source_fts t
          CROSS JOIN files f ON f.source_rowid=t.rowid
          WHERE source_fts MATCH ? AND f.worktree=? AND (?='' OR f.language=?) LIMIT ?`
		args = []any{nil, wt, lang, lang, maxTermFiles + 1}
	}
	// Each subsequent call replaces the returned list.
	var ids []int64
	return func(match string) ([]int64, error) {
		args[0] = match
		ids = ids[:0]
		err := store.ReadRows(ctx, c, query, func(rows *sql.Rows) error {
			for rows.Next() {
				var id int64
				if err := rows.Scan(&id); err != nil {
					return err
				}
				ids = append(ids, id)
			}
			return nil
		}, args...)
		return ids, err
	}, nil
}

type sourceTerms struct {
	matched map[int64]topicWords
	weights wordScores
}

func (q conceptQuery) sourceTerms(ctx context.Context, c store.Conn, wt, lang string) (sourceTerms, error) {
	terms := sourceTerms{matched: make(map[int64]topicWords)}
	postings, err := sourcePostings(ctx, c, wt, lang)
	if err != nil {
		return terms, err
	}
	var selective []string
	var broad [maxConceptTerms]string
	for i, term := range q.words {
		match := sourceWordQuery(term)
		ids, err := postings(match)
		if err != nil {
			return terms, err
		}
		if len(ids) > maxTermFiles {
			broad[i] = match
			continue
		}
		if len(ids) == 0 {
			continue
		}
		selective = append(selective, match)
		terms.weights[i] = math.Log1p(float64(maxTermFiles) / float64(len(ids)))
		for _, id := range ids {
			terms.matched[id] |= 1 << i
		}
	}
	if len(selective) == 0 {
		return terms, nil
	}
	// A common word can corroborate an already selected file. Never
	// use an arbitrary prefix of an oversize posting list.
	scope := "(" + strings.Join(selective, " OR ") + ")"
	for i, term := range broad {
		if term == "" {
			continue
		}
		ids, err := postings(term + " AND " + scope)
		if err != nil {
			return terms, err
		}
		if len(ids) <= maxTermFiles {
			for _, id := range ids {
				terms.matched[id] |= 1 << i
			}
		}
	}
	return terms, nil
}

func (t sourceTerms) score(r *conceptRanker, file string, id int64) float64 {
	mask := t.matched[id]
	base := path.Base(file)
	name := r.matching(searchWords(strings.TrimSuffix(base, path.Ext(base)), 24))
	dir := r.matching(searchWords(path.Dir(file), 24))
	if (mask | name | dir).count() < 2 {
		return 0
	}
	var score float64
	for i := range r.words {
		w := max(1.0, t.weights[i])
		if mask&(1<<i) != 0 {
			score += w
		}
		if name&(1<<i) != 0 {
			score += 1.2 * w
		} else if dir&(1<<i) != 0 {
			score += .6 * w
		}
	}
	return score
}

func (q conceptQuery) sourceFiles(ctx context.Context, c store.Conn, wt, lang string) ([]sourceCandidate, error) {
	terms, err := q.sourceTerms(ctx, c, wt, lang)
	if err != nil || len(terms.matched) == 0 {
		return nil, err
	}
	ids := make([]int64, 0, len(terms.matched))
	for id := range terms.matched {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	ranker := newConceptRanker(q, nil)
	var files []sourceCandidate
	err = store.ReadRows(ctx, c, `
SELECT j.value,f.path,f.content_hash,f.size
  FROM json_each(?) j
 CROSS JOIN files f ON f.source_rowid=j.value AND f.worktree=?
 WHERE (?='' OR f.language=?)`, func(rows *sql.Rows) error {
		for rows.Next() {
			var f sourceCandidate
			var id int64
			if err := rows.Scan(&id, &f.path, &f.hash, &f.size); err != nil {
				return err
			}
			if !isGeneratedPath(f.path) {
				if f.score = terms.score(ranker, f.path, id); f.score > 0 {
					files = append(files, f)
				}
			}
		}
		return nil
	}, string(data), wt, lang, lang)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(a, b sourceCandidate) int {
		return cmp.Or(cmp.Compare(b.score, a.score), cmp.Compare(b.size, a.size), strings.Compare(a.path, b.path))
	})
	return files[:min(maxSourceFiles, len(files))], nil
}
