package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/terms"
)

// Read the file hashes and declaration extents in one snapshot. Release
// the database before consulting Git or reading any source bytes.
func (e *Engine) sourceHits(ctx context.Context, wt, lang string, q conceptQuery, minimum int) ([]conceptHit, error) {
	var files []sourceCandidate
	var paths []string
	var byFile map[string][]conceptHit
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		var err error
		files, err = q.sourceFiles(ctx, c, wt, lang)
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

	// This is an optional expansion. If the current checkout can't be
	// verified, keep just the declaration results.
	listed, err := liveGitPaths(ctx, wt, paths...)
	if err != nil {
		return nil, ctx.Err()
	}
	root, err := openWorktree(wt)
	if err != nil {
		return nil, ctx.Err()
	}
	defer root.Close()
	reader := evidenceReader{root: root, remaining: MaxEvidenceBytes}
	// Nested declarations can overlap. Bound work separately from file IO.
	remaining := 2 * MaxEvidenceBytes
	ranker := newConceptRanker(q, nil)
	var hits []conceptHit
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if len(byFile[file.path]) == 0 || listed != nil && !listed[file.path] {
			continue
		}
		src, ok := reader.read(file.path, file.hash)
		if !ok {
			continue
		}
		location := locationTerms(file.path)
		for _, h := range byFile[file.path] {
			if h.start >= h.end || h.end > uint(len(src)) || h.end-h.start > uint(min(maxEvidenceBody, remaining)) {
				continue
			}
			remaining -= int(h.end - h.start)
			h.location = location
			h.result.fileHash = file.hash
			if ranker.scoreSource(&h, src[h.start:h.end], minimum) {
				hits = append(hits, h)
			}
		}
	}
	slices.SortStableFunc(hits, func(a, b conceptHit) int { return compareConcepts(&a, &b) })
	return hits[:min(questionWindow, len(hits))], ctx.Err()
}

// One matching word in an unrelated file doesn't establish a subject.
// A single-statement wrapper also needs a match beyond its own name.
func (r *conceptRanker) scoreSource(h *conceptHit, src []byte, minimum int) bool {
	body := r.matchSource(src)
	if body == 0 {
		return false
	}
	b := r.describe(h)
	if h.result.form == parse.BodySimple && body&^b.name == 0 {
		return false
	}
	covered := (body | b.scope).count()
	if covered < minimum || b.scope == 0 && body.count() < 3 {
		return false
	}
	h.behavior = b
	// Favour coverage first, with extra credit for direct mentions
	// in the operation and in its name. Repetitions get no bonus.
	score := float64(covered) + .45*float64(body.count()) + .4*float64(b.name.count())
	if h.result.form == parse.BodyCompound {
		score *= 1.25
	}
	h.result.Score = score
	return true
}

func (r *conceptRanker) matchSource(src []byte) topicWords {
	var matched topicWords
	for _, word := range terms.Words(string(src)) {
		if len(word) < 2 || len(word) > 64 {
			continue
		}
		word = strings.ToLower(terms.SingularAcronym(word))
		if !graphFiller(word) {
			matched |= r.matching([]string{word})
		}
	}
	return matched
}

// Interleave files by declaration order. Large files cannot consume
// the whole window before the next selected file gets a turn.
func sourceSpans(ctx context.Context, c store.Conn, wt string, paths []string) (map[string][]conceptHit, error) {
	data, err := json.Marshal(paths)
	if err != nil {
		return nil, err
	}
	hits := make(map[string][]conceptHit)
	err = store.ReadRows(ctx, c, `
SELECT n.id,n.name,n.qualified_name,n.kind,f.language,f.path,n.start_line,n.start_byte,n.end_byte,n.signature,n.body_form
 FROM json_each(?) j
 CROSS JOIN files f ON f.worktree=? AND f.path=j.value
 CROSS JOIN nodes n ON n.file_id=f.id
 WHERE n.kind IN ('function','method','constructor','binding') AND n.is_test=0
 ORDER BY row_number() OVER (PARTITION BY j.key ORDER BY n.start_byte,n.id), j.key
 LIMIT 1536`, func(rows *sql.Rows) error {
		for rows.Next() {
			var h conceptHit
			r := &h.result
			if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path, &r.Line, &h.start, &h.end, &r.Signature, &r.form); err != nil {
				return err
			}
			hits[r.Path] = append(hits[r.Path], h)
		}
		return nil
	}, string(data), wt)
	return hits, err
}
