package memory

import (
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/terms"
)

// A borderline score can reflect a mismatch in word forms, particularly
// when a note contains code. Only try to recover the absolute leader.
// Relative keyword ranks and recency must not open the relevance gate.
func (m *textMatches) corroboratedNote(q RecallQuery, scores map[string]float64, docs map[string]textEvidence, sem *semanticHits) string {
	if len(scores) < 2 || len(q.Files)+len(q.Symbols) != 0 || !plainQuestion(q.TaskHint) {
		return ""
	}
	var id string
	var best, next float64
	for key, rank := range m.ranks {
		score := rank.semantic + docs[key].lexicalScore()
		if score > best {
			id, next, best = key, best, score
		} else {
			next = max(next, score)
		}
	}
	doc, evidence := docs[id], sem.matches[id]
	if best < longNoteFloor || next >= min(isolatedFloor, best) || scores[id] < contextItemFloor ||
		evidence.cosine < floorItemCos || doc.shortText == "" {
		return ""
	}
	// With little lexical coverage require the contextual model to
	// separate this note from the alternatives as well.
	floor := contextItemFloor
	if doc.coverage < floorGateCov {
		floor = longNoteFloor
		for other, score := range scores {
			if other != id && score >= longNoteFloor {
				return ""
			}
		}
	}
	if !evidence.supportsRemainder(q.TaskHint, doc.shortText, floor) || !twoTerms(q.TaskHint, doc.shortText) {
		return ""
	}
	return id
}

// Allow short initialisms in ordinary questions. Keep the existing
// handling for file names, quoted literals, mixed case and numbers.
func plainQuestion(s string) bool {
	// Limit word comparisons on long pasted prompts, even if they do
	// not contain any obvious code.
	if len(s) > 512 {
		return false
	}
	if !terms.HasLiteral(s) {
		return true
	}
	for word := range strings.FieldsSeq(strings.TrimRight(s, ".?!")) {
		if terms.HasLiteral(word) && (len(word) > 4 || strings.Trim(word, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") != "") {
			return false
		}
	}
	return true
}

// Require one exact content word and a second independent term.
// Do not count repetitions or use the same word for both matches.
func twoTerms(question, text string) bool {
	words := map[string]string{}
	for _, word := range terms.CodeWords(text) {
		if w := terms.Fold(word); len(w) >= 3 && !terms.IsPromptWord(w) {
			words[detailKey(w)] = w
		}
	}
	var exact string
	var rest []string
	for _, word := range terms.CodeWords(question) {
		w := terms.Fold(word)
		if len(w) < 3 || terms.IsPromptWord(w) {
			continue
		}
		key := detailKey(w)
		if words[key] != "" {
			if exact != "" && exact != key {
				return true
			}
			exact = key
		} else {
			rest = append(rest, w)
		}
	}
	if exact == "" {
		return false
	}
	delete(words, exact)
	model := embedding.Default()
	var a, b embedding.Buffer
	for _, w := range rest {
		v := a.Embed(model, w)
		if len(v) == 0 {
			continue
		}
		for _, word := range words {
			if y := b.Embed(model, word); len(v) == len(y) && dotProduct(v, y) >= .5 {
				return true
			}
		}
	}
	return false
}
