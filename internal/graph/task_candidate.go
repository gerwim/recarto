package graph

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/embedding/minilm"
)

// TaskCandidates retains up to two declarations per spelling for the
// caller's ambiguity check across repositories. A positive score means
// the task independently supports showing the location as a suggestion.
// A zero score still counts toward ambiguity.
func (e *Engine) TaskCandidates(ctx context.Context, wt, task string, names []string) ([]SearchResult, error) {
	q := parseConcept(task)
	if len(q.words) == 0 || len(names) == 0 {
		return nil, nil
	}
	hints := TaskHints{Names: names, ExcludeTests: true}
	hits, err := e.TaskSubjects(ctx, wt, hints, 2*len(names))
	if err != nil {
		return nil, err
	}
	var docs []*conceptHit
	var targets []*SearchResult
	for i := range hits {
		hits[i].Score = 0
		if ValueTier(hits[i]) != 0 {
			continue
		}
		h := &conceptHit{result: hits[i]}
		ok, err := e.describeCandidate(ctx, wt, h)
		if err != nil {
			return nil, err
		}
		if ok {
			docs = append(docs, h)
			targets = append(targets, &hits[i])
		}
	}
	if len(docs) > 0 {
		e.scoreCandidates(ctx, q, docs)
		for i, h := range docs {
			targets[i].Score = h.result.Score
		}
	}
	return hits, ctx.Err()
}

// Verify the definition survived any intervening refresh. Exclude the
// path so a question about a file's topic cannot validate every guess in it.
func (e *Engine) describeCandidate(ctx context.Context, wt string, h *conceptHit) (bool, error) {
	r := h.result
	err := e.st.DB.QueryRowContext(ctx, `
 SELECT coalesce(t.documentation,'')
 FROM nodes n
 CROSS JOIN files f ON f.id=n.file_id
 CROSS JOIN node_fts_rows m ON m.node_id=n.id
 CROSS JOIN nodes_fts_stem t ON t.rowid=m.fts_rowid AND t.node_id=m.node_id
 WHERE n.id=? AND f.worktree=? AND f.path=? AND f.content_hash=?`,
		r.NodeID, wt, r.Path, r.fileHash).Scan(&h.documentation)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// One exact name is already supplied by the caller. The relevance
// threshold is lower than for opening a page from semantics alone.
func (e *Engine) scoreCandidates(ctx context.Context, q conceptQuery, hits []*conceptHit) {
	mode := searchMode()
	if mode == contextualSimilarity {
		if model := minilm.Default(); model != nil {
			query, docs := e.descriptions.encode(ctx, model, strings.Join(q.words, " "), hits, semanticDescription)
			for i, h := range hits {
				if s := similarity(query, docs[i]); s >= .2 {
					h.result.Score = s
				}
			}
			return
		}
	}
	var model *embedding.Model
	if mode != lexicalOnly {
		model = embedding.Default()
	}
	r := newConceptRanker(q, model)
	query := r.centroid()
	for _, h := range hits {
		if query != nil {
			if s := similarity(query, model.Embed(semanticDescription(h))); s >= .25 {
				h.result.Score = s
			}
			continue
		}
		b := r.describe(h)
		h.result.Score = float64((b.scope | b.doc).count())
	}
}
