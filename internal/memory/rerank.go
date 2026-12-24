package memory

import (
	"context"
	"maps"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/terms"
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
			m.rerank(len(terms), lex, sem, scores, evidence, e.floor)
			if !m.related {
				m.keepIsolated(q, scores, evidence, sem)
			}
			return
		}
	}
	if e.floor {
		m.related = applyFloor(m.ranks, evidence, sem)
		if !m.related && e.emb == nil {
			m.recoverKeywords(q, terms, lex, evidence)
		}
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

const (
	contextItemFloor = .22
	shortNoteFloor   = .40
	longNoteFloor    = .30
	isolatedFloor    = (shortNoteFloor + longNoteFloor) / 2
)

// A short note covers less ground and tends to have a higher cosine
// even on incidental matches. Relax the entry threshold gradually as
// the indexed text grows.
func (d textEvidence) threshold() float64 {
	return shortNoteFloor - (shortNoteFloor-longNoteFloor)*min(1, max(0, float64(d.size-160)/480))
}

// Long prompts often quote several errors or names. Keep the full
// document's lexical evidence in play even beyond the encoder's window.
// Only absolute evidence opens the relevance gate. Relative BM25 scores
// can rank a weak match first in a collection with no relevant notes.
func (m *textMatches) rerank(termCount int, lex []LexResult, sem *semanticHits, contextual map[string]float64, docs map[string]textEvidence, floor bool) {
	bmWeight := min(.40, float64(termCount)*.01)
	bm := make(map[string]float64, len(lex))
	for _, hit := range lex {
		bm[hit.ID] = hit.Score
	}
	open := !floor
	for id := range m.ranks {
		doc := docs[id]
		sim := .8*max(0, contextual[id]) + .2*max(0, sem.matches[id].cosine)
		lexical := doc.lexicalScore()
		absolute := sim + lexical
		if absolute >= doc.threshold() || doc.coverage >= .5 {
			open = true
		}
		if floor && absolute < contextItemFloor && doc.coverage < .2 {
			delete(m.ranks, id)
			continue
		}
		// A single incidental word can get a normalized BM25 of 1 in
		// a sparse collection. Award the full relative boost only when
		// the document covers at least 40% of the request by IDF.
		boost := bmWeight * bm[id] * min(1, doc.coverage/.4)
		m.ranks[id] = textRank{lexical: lexical + boost, semantic: sim}
	}
	m.related = open
}

func (d textEvidence) lexicalScore() float64 { return .2 * d.coverage }

// If no note cleared its usual floor, admit at most one short note.
// Prefer a clear contextual winner. A weaker candidate needs separate
// word support. A relative BM25 win alone cannot reopen the gate.
func (m *textMatches) keepIsolated(q RecallQuery, scores map[string]float64, docs map[string]textEvidence, sem *semanticHits) {
	id := isolatedNote(q, scores)
	rank, ok := m.ranks[id]
	if id == "" || !ok || rank.semantic+docs[id].lexicalScore() < isolatedFloor ||
		!sem.matches[id].supportsRemainder(q.TaskHint, docs[id].shortText, contextItemFloor) {
		id = m.corroboratedNote(q, scores, docs, sem)
		rank = m.ranks[id]
	}
	clear(m.ranks)
	if id != "" {
		m.ranks[id] = rank
		m.related = true
	}
}

// Only ordinary prose is eligible. Require a comparison and abstain if
// another candidate reaches even the more permissive long-note floor.
func isolatedNote(q RecallQuery, scores map[string]float64) string {
	if len(scores) < 2 || len(q.Files)+len(q.Symbols) != 0 || terms.HasLiteral(q.TaskHint) {
		return ""
	}
	var match string
	for id, score := range scores {
		if score < longNoteFloor {
			continue
		}
		if match != "" || score < isolatedFloor {
			return ""
		}
		match = id
	}
	return match
}
