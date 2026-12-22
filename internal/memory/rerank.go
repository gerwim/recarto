package memory

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
)

// Keep the inexpensive reciprocal-rank path for short keywords, explicit
// identifiers, hooks and custom embedders. Prose benefits from a second
// pass that can distinguish a strong match from an incidental shared word.
func (e *Engine) refineText(ctx context.Context, q RecallQuery, text string, lex []LexResult, sem *semanticHits, m *textMatches) {
	contextual := e.contextual && e.emb == embedding.Default() && sem != nil && len(sem.ranked) > 0 && prose(q.TaskHint)
	if !contextual && !e.floor {
		return
	}
	terms := queryTerms(text)
	if len(terms) == 0 {
		return
	}
	if len(m.ranks) == 0 {
		m.related = !e.floor
		return
	}
	evidence, err := e.textEvidence(ctx, terms, slices.Collect(maps.Keys(m.ranks)), q.Kind)
	if err != nil {
		// Preserve the unfiltered first pass when FTS metadata is unavailable.
		return
	}
	if contextual {
		scores := e.contextScores(ctx, q, contextCandidates(lex, sem))
		if len(scores) > 0 {
			m.rerank(terms, lex, sem, scores, evidence, e.floor)
			return
		}
	}
	if e.floor {
		m.related = applyFloor(m.ranks, evidence, sem)
	}
}

func prose(s string) bool {
	count := 0
	for range strings.FieldsSeq(s) {
		count++
		if count >= 3 {
			return true
		}
	}
	return false
}

// A short note covers less ground and tends to have a higher cosine
// even on incidental matches. Relax the entry threshold gradually as
// the indexed text grows.
func (d textEvidence) threshold() float64 {
	return 0.40 - 0.10*min(1, max(0, float64(d.size-160)/480))
}

// Long prompts often quote several errors or names. Keep the full
// document's lexical evidence in play even beyond the encoder's window.
// Only absolute evidence opens the relevance gate. Relative BM25 scores
// can rank a weak match first in a collection with no relevant notes.
func (m *textMatches) rerank(terms []string, lex []LexResult, sem *semanticHits, contextual map[string]float64, docs map[string]textEvidence, floor bool) {
	bmWeight := min(.40, float64(len(terms))*.01)
	bm := make(map[string]float64, len(lex))
	for _, hit := range lex {
		bm[hit.ID] = hit.Score
	}
	open := !floor
	for id := range m.ranks {
		doc := docs[id]
		sim := .8*max(0, contextual[id]) + .2*max(0, sem.cos[id])
		lexical := .2 * doc.coverage
		absolute := sim + lexical
		if absolute >= doc.threshold() || doc.coverage >= .5 {
			open = true
		}
		if floor && absolute < .22 && doc.coverage < .2 {
			delete(m.ranks, id)
			continue
		}
		m.ranks[id] = textRank{lexical: lexical + bmWeight*bm[id], semantic: sim}
	}
	m.related = open
	if !open {
		clear(m.ranks)
	}
}
