package memtext

import (
	"strings"
	"unicode"

	"github.com/gerwim/recarto/internal/terms"
)

// Tokenize lowercases text and returns a deduplicated token list containing
// both the original tokens and their identifier-split components.
func Tokenize(text string) []string {
	raw := strings.FieldsFuncSeq(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) &&
			r != '_' && r != '-' && r != '.' && r != '/'
	})
	seen := map[string]bool{}
	var out []string
	add := func(w string) {
		w = strings.ToLower(strings.TrimSpace(w))
		if w == "" || seen[w] {
			return
		}
		seen[w] = true
		out = append(out, w)
	}
	for tok := range raw {
		add(tok)
		for field := range strings.FieldsFuncSeq(tok, terms.Separator) {
			for _, part := range terms.Camel(field) {
				add(part)
			}
		}
	}
	return out
}
