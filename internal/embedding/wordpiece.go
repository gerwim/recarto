package embedding

import (
	"errors"
	"fmt"
	"iter"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/terms"
)

// WordPiece holds an immutable, uncased BERT vocabulary. Whole words
// and continuation pieces have separate namespaces.
type WordPiece struct {
	initial, continuation map[string]int32
}

// NewWordPiece reads one token per line in vocabulary order.
func NewWordPiece(vocab []byte, rows int) (*WordPiece, error) {
	if rows <= 0 || rows > len(vocab) || rows > math.MaxInt32 {
		return nil, errors.New("invalid vocabulary size")
	}
	v := &WordPiece{
		initial:      make(map[string]int32, rows),
		continuation: make(map[string]int32, rows/2),
	}
	id := 0
	for line := range strings.Lines(string(vocab)) {
		token := strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		if token == "" || id >= rows {
			return nil, fmt.Errorf("invalid vocabulary row %d", id)
		}
		if suffix, ok := strings.CutPrefix(token, "##"); ok && suffix != "" {
			v.continuation[suffix] = int32(id)
		} else {
			v.initial[token] = int32(id)
		}
		id++
	}
	if id != rows {
		return nil, fmt.Errorf("vocabulary has %d rows, want %d", id, rows)
	}
	return v, nil
}

// Encode returns at most limit tokens. Use a negative unknown ID to skip
// unrecognized words. Both models treat literal bracketed markers in user
// text as punctuation and words. Special IDs are added by the caller.
func (v *WordPiece) Encode(text string, limit int, unknown int32) []int32 {
	return v.encode(nil, text, limit, unknown)
}

func (v *WordPiece) encode(ids []int32, text string, limit int, unknown int32) []int32 {
	if limit <= 0 {
		return nil
	}
	for word := range preTokens(normalize(text)) {
		var ok bool
		ids, ok = v.appendWord(ids, word)
		if !ok && unknown >= 0 {
			ids = append(ids, unknown)
		}
		if len(ids) >= limit {
			return ids[:limit]
		}
	}
	return ids
}

// A failed continuation makes the entire word unknown. Even when the
// output limit falls inside this word, check the remaining pieces first.
func (v *WordPiece) appendWord(ids []int32, word string) ([]int32, bool) {
	if utf8.RuneCountInString(word) > 100 {
		return ids, false
	}
	start := len(ids)
	pieces := v.initial
	for len(word) > 0 {
		end := len(word)
		for ; end > 0; end-- {
			if id, ok := pieces[word[:end]]; ok {
				ids = append(ids, id)
				break
			}
		}
		if end == 0 {
			return ids[:start], false
		}
		word = word[end:]
		pieces = v.continuation
	}
	return ids, true
}

func normalize(s string) string {
	// Most ranking inputs are already lowercase words. Printable ASCII
	// needs no cleanup, decomposition or extra token boundaries.
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] >= 0x7f {
			return normalizeUnicode(s)
		}
	}
	return strings.ToLower(s)
}

func normalizeUnicode(s string) string {
	var clean strings.Builder
	for _, r := range s {
		if r == '\t' || r == '\n' || r == '\r' {
			clean.WriteByte(' ')
			continue
		}
		if r == 0 || r == '\uFFFD' || unicode.In(r, unicode.C) {
			continue
		}
		if unicode.IsSpace(r) {
			r = ' '
		}
		if isCJK(r) {
			clean.WriteByte(' ')
			clean.WriteRune(r)
			clean.WriteByte(' ')
		} else {
			clean.WriteRune(r)
		}
	}
	return terms.Fold(clean.String())
}

func preTokens(s string) iter.Seq[string] {
	return func(yield func(string) bool) {
		start := 0
		for i, r := range s {
			if r != ' ' && !isPunctuation(r) {
				continue
			}
			if i > start && !yield(s[start:i]) {
				return
			}
			start = i + utf8.RuneLen(r)
			if r != ' ' && !yield(s[i:start]) {
				return
			}
		}
		if start < len(s) {
			yield(s[start:])
		}
	}
}

func isPunctuation(r rune) bool {
	return r >= 33 && r <= 47 || r >= 58 && r <= 64 || r >= 91 && r <= 96 || r >= 123 && r <= 126 || unicode.IsPunct(r)
}

func isCJK(r rune) bool {
	return r >= 0x4E00 && r <= 0x9FFF || r >= 0x3400 && r <= 0x4DBF ||
		r >= 0x20000 && r <= 0x2A6DF || r >= 0x2A700 && r <= 0x2B73F ||
		r >= 0x2B740 && r <= 0x2B81F || r >= 0x2B820 && r <= 0x2CEAF ||
		r >= 0xF900 && r <= 0xFAFF || r >= 0x2F800 && r <= 0x2FA1F
}
