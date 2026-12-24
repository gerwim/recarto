package memory

import (
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/terms"
)

// A note on a topic can still miss the detail being asked for. For a
// borderline result only, remove the shared content words from the
// question. Require the remaining request to support the same note.
// This reuses the first pass's Model2Vec vector and indexed terms.
func (m semanticEvidence) supportsRemainder(hint, indexed string) bool {
	if indexed == "" || len(m.vector) == 0 {
		return false
	}
	rest := unmatchedQuestion(hint, indexed)
	if rest == "" {
		return false
	}
	if rest == hint {
		return m.cosine >= contextItemFloor
	}
	v := embedding.Default().Embed(rest)
	return len(v) == len(m.vector) && dotProduct(v, m.vector) >= contextItemFloor
}

// Preserve punctuation and prompt words around the missing detail.
// Return an empty string when only request scaffolding remains.
func unmatchedQuestion(hint, indexed string) string {
	words := make(map[string]bool)
	for _, word := range terms.CodeWords(indexed) {
		words[terms.Fold(terms.SingularAcronym(word))] = true
	}
	var b strings.Builder
	last := 0
	var detail bool
	for i, raw := range terms.CodeWords(hint) {
		word := terms.Fold(terms.SingularAcronym(raw))
		if len(word) < 2 || terms.IsPromptWord(word) {
			continue
		}
		if !words[word] {
			detail = true
			continue
		}
		b.WriteString(hint[last:i])
		b.WriteByte(' ')
		last = i + len(raw)
	}
	if !detail {
		return ""
	}
	if last == 0 {
		return hint
	}
	b.WriteString(hint[last:])
	return strings.Join(strings.Fields(b.String()), " ")
}
