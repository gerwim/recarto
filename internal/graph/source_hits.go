package graph

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/gerwim/recarto/internal/store"
)

// Read the file hashes and declaration extents in one snapshot. Release
// the database before consulting Git or reading any source bytes.
func (e *Engine) sourceHits(ctx context.Context, checkout *sourceCheckout, lang string, ranking sourceRanking) ([]conceptHit, error) {
	wt := checkout.worktree
	var files []sourceCandidate
	var paths []string
	var byFile map[string][]*conceptHit
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		var err error
		files, err = ranking.lexical.query.sourceFiles(ctx, c, wt, lang)
		if err != nil || len(files) == 0 {
			return err
		}
		for _, f := range files {
			paths = append(paths, f.path)
		}
		byFile, err = sourceSpans(ctx, c, wt, paths)
		return err
	})
	if err != nil || len(byFile) == 0 {
		return nil, err
	}

	// Nested declarations can overlap. Bound work separately from file IO.
	remaining := 2 * MaxEvidenceBytes
	var hits []conceptHit
	err = checkout.scan(ctx, files, func(file sourceCandidate, src []byte) {
		location := locationTerms(file.path)
		for _, h := range byFile[file.path] {
			if h.start >= h.end || h.end > uint(len(src)) || h.end-h.start > uint(min(maxEvidenceBody, remaining)) {
				continue
			}
			remaining -= int(h.end - h.start)
			h.location = location
			h.result.fileHash = file.hash
			fileScore := file.score / files[0].score
			match := ranking.score(h, src[h.start:h.end], fileScore)
			traceSearch(ctx, "scanned", h)
			if match.direct {
				hits = append(hits, *h)
				traceSearch(ctx, "direct", h)
			}
			if ranking.passages != nil && match.words != 0 {
				traceSearch(ctx, "provisional", h)
				ranking.passages.consider(*h, src, fileScore, match)
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if ranking.passages != nil {
		hits, err = ranking.passages.rank(ctx, ranking.semantic, hits)
		if err != nil {
			return nil, err
		}
	}
	slices.SortStableFunc(hits, func(a, b conceptHit) int { return compareConcepts(&a, &b) })
	traceSearch(ctx, "bodies", hits)
	// Overloads must not fill the short window before different
	// locations have a chance to enter rank fusion.
	const maxSourceHits = 20
	seen := make(map[string]bool)
	kept := hits[:0]
	for i := range hits {
		k := navigationKey(hits[i].result)
		if !seen[k] {
			seen[k] = true
			kept = append(kept, hits[i])
			if len(kept) == maxSourceHits {
				break
			}
		}
	}
	return kept, ctx.Err()
}

// Interleave files by declaration order. Large files cannot consume
// the whole window before the next selected file gets a turn.
func sourceSpans(ctx context.Context, c store.Conn, wt string, paths []string) (map[string][]*conceptHit, error) {
	data, err := json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	const limit = 1536
	const candidates = `
 FROM json_each(?) j
 CROSS JOIN files f ON f.worktree=? AND f.path=j.value
 CROSS JOIN nodes n ON n.file_id=f.id`
	// The file index can prove the entire set fits without reading any
	// declaration payload. Only oversize sets need a window over file ranks.
	var large bool
	files := string(data)
	if err := c.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+candidates+" LIMIT 1 OFFSET ?)", files, wt, limit).Scan(&large); err != nil {
		return nil, err
	}
	query := `
SELECT n.id,n.name,n.qualified_name,n.kind,f.language,f.path,n.start_line,n.start_byte,n.end_byte,n.signature,n.body_form` + candidates + `
 WHERE n.kind IN ('function','method','constructor','binding') AND n.is_test=0`
	if large {
		query += ` ORDER BY row_number() OVER (PARTITION BY j.key ORDER BY n.start_byte,n.id), j.key`
	}
	hits := make(map[string][]*conceptHit, len(paths))
	err = store.ReadRows(ctx, c, query+" LIMIT ?", func(rows *sql.Rows) error {
		for rows.Next() {
			var h conceptHit
			r := &h.result
			if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path, &r.Line, &h.start, &h.end, &r.Signature, &r.form); err != nil {
				return err
			}
			hits[r.Path] = append(hits[r.Path], &h)
		}
		return nil
	}, files, wt, limit)
	if !large {
		for _, group := range hits {
			slices.SortFunc(group, func(a, b *conceptHit) int {
				return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(a.result.NodeID, b.result.NodeID))
			})
		}
	}
	return hits, err
}
