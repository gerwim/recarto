package memtext

import (
	"strings"
	"unicode"

	"github.com/gerwim/recarto/internal/terms"
)

// Tokenize lowercases text and returns a deduplicated token list containing
// both the original tokens and their identifier-split components.
func Tokenize(text string) []string {
	return tokenize(text, nil, map[string]bool{})
}

// TokenBuffer reuses storage while comparing a sequence of candidate
// documents. The result is valid only until the next Tokenize call.
type TokenBuffer struct {
	words []string
	seen  map[string]bool
}

func (b *TokenBuffer) Tokenize(text string) []string {
	if b.seen == nil {
		b.seen = map[string]bool{}
	}
	clear(b.seen)
	clear(b.words)
	b.words = tokenize(text, b.words[:0], b.seen)
	return b.words
}

func tokenize(text string, out []string, seen map[string]bool) []string {
	raw := strings.FieldsFuncSeq(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) &&
			r != '_' && r != '-' && r != '.' && r != '/'
	})
	add := func(w string) {
		w = strings.ToLower(w)
		if w == "" || seen[w] {
			return
		}
		seen[w] = true
		out = append(out, w)
	}
	for tok := range raw {
		add(tok)
		for _, part := range terms.Words(tok) {
			if len(part) != len(tok) {
				add(part)
			}
		}
	}
	return out
}
