package memory

import (
	"context"
	"database/sql"
	"math"
	"strings"
	"unicode"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/terms"
)

// These thresholds are calibrated for embedding.ModelID; recalibrate when the
// embedding model or tokenizer changes.
const (
	floorGateCos = 0.55
	floorGateCov = 0.25
	floorItemCos = 0.35
	floorItemCov = 0.15
)

func ftsSeparator(r rune) bool {
	return !unicode.IsLetter(r) && !unicode.IsDigit(r)
}

func queryTerms(text string) []string {
	folded := terms.Fold(strings.Join(memtext.Tokenize(text), " "))
	seen := make(map[string]bool)
	var terms []string
	for term := range strings.FieldsFuncSeq(folded, ftsSeparator) {
		if !seen[term] {
			terms = append(terms, term)
			seen[term] = true
		}
	}
	return terms
}

// Estimate coverage once for each active candidate. The same evidence
// drives the keyword floor and the contextual pass.
type textEvidence struct {
	coverage  float64
	size      int
	shortText string
}

// On stores without planner statistics an active-status lookup can
// scan most of the table. Prefer the shortlist's primary keys.
const textEvidenceSQL = `SELECT id, search_text FROM memories
        WHERE likely(status='active') AND (?='' OR kind=?) AND id IN (%s)`

func (e *Engine) textEvidence(ctx context.Context, terms, ids []string, kind Kind) (map[string]textEvidence, error) {
	weights, err := e.idfWeights(ctx, terms)
	if err != nil {
		return nil, err
	}
	docs := make(map[string]textEvidence, len(ids))
	err = queryIn(ctx, e.st.DB, textEvidenceSQL, ids, func(rows *sql.Rows) error {
		for rows.Next() {
			var id, text string
			if err := rows.Scan(&id, &text); err != nil {
				return err
			}
			doc := textEvidence{coverage: coverage(terms, text, weights), size: len(text)}
			// Only short notes are eligible for the isolated-match check.
			if doc.threshold() > isolatedFloor {
				doc.shortText = text
			}
			docs[id] = doc
		}
		return nil
	}, kind, kind)
	return docs, err
}

func applyFloor(candidates map[string]textRank, docs map[string]textEvidence, sem *semanticHits) bool {
	open := false
	for id := range candidates {
		cov := docs[id].coverage
		var cos float64
		if sem != nil {
			cos = sem.matches[id].cosine
		}
		if cos >= floorGateCos || cov >= floorGateCov {
			open = true
		}
		if cos < floorItemCos && cov < floorItemCov {
			delete(candidates, id)
		}
	}
	if !open {
		clear(candidates)
	}
	return open
}

func (e *Engine) idfWeights(ctx context.Context, terms []string) (map[string]float64, error) {
	var n int
	if err := e.st.DB.QueryRowContext(ctx, `SELECT count(*) FROM memories WHERE status='active'`).Scan(&n); err != nil {
		return nil, err
	}
	df := make(map[string]int, len(terms))
	err := queryIn(ctx, e.st.DB, `SELECT term, doc FROM memories_fts_vocab WHERE term IN (%s)`, terms, func(rows *sql.Rows) error {
		for rows.Next() {
			var term string
			var count int
			if err := rows.Scan(&term, &count); err != nil {
				return err
			}
			df[term] = count
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	weights := make(map[string]float64, len(terms))
	for _, term := range terms {
		weights[term] = math.Log(1 + (float64(n-df[term])+0.5)/(float64(df[term])+0.5))
	}
	return weights, nil
}

// Stream the document and keep only query terms. A long memory with
// repeated words contributes each term's weight at most once.
func coverage(query []string, text string, weights map[string]float64) float64 {
	if len(query) == 0 {
		return 0
	}
	present := make(map[string]bool)
	for term := range strings.FieldsFuncSeq(terms.Fold(text), ftsSeparator) {
		if _, ok := weights[term]; ok {
			present[term] = true
			if len(present) == len(query) {
				break
			}
		}
	}
	var total, matched float64
	for _, term := range query {
		weight := weights[term]
		total += weight
		if present[term] {
			matched += weight
		}
	}
	if total == 0 {
		return 0
	}
	return matched / total
}

// With embeddings off, one or two recorded words can have much less
// IDF than the rest of a question, especially in small stores. If the
// normal floor found nothing, look for a single short note covering
// at least half the subject. A lone word must cover it completely.
func (m *textMatches) recoverKeywords(q RecallQuery, tokens []string, hits []LexResult, docs map[string]textEvidence) {
	if q.LexicalOnly || q.Baseline || len(q.Files)+len(q.Symbols) != 0 || !prose(q.TaskHint) || terms.HasLiteral(q.TaskHint) {
		return
	}
	var subject []string
	for _, word := range tokens {
		if !terms.IsPromptWord(word) {
			subject = append(subject, word)
		}
	}
	if len(subject) == 0 || len(subject) == len(tokens) {
		return
	}
	unit := make(map[string]float64, len(subject))
	for _, word := range subject {
		unit[word] = 1
	}
	minimum := .5
	if len(subject) <= 2 {
		minimum = 1
	}
	var best float64
	winner := -1
	for i, hit := range hits {
		score := coverage(subject, docs[hit.ID].shortText, unit)
		if score < minimum {
			continue
		}
		switch {
		case score > best:
			winner, best = i, score
		case score == best:
			winner = -1
		}
	}
	if winner >= 0 {
		m.ranks[hits[winner].ID] = textRank{lexical: reciprocalRank(winner)}
		m.related = true
	}
}
