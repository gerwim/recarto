package terms

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Fold matches FTS5 unicode61's lowercase/diacritic-folded term behavior.
func Fold(s string) string {
	// Most identifiers and pre-tokenized memory text are ASCII. Avoid
	// building a copy when they are already lowercase.
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return foldUnicode(s)
		}
	}
	return strings.ToLower(s)
}

func foldUnicode(s string) string {
	decomposed := norm.NFD.String(s)
	var folded strings.Builder
	folded.Grow(len(s))
	for _, r := range decomposed {
		if !unicode.Is(unicode.Mn, r) {
			folded.WriteRune(unicode.ToLower(r))
		}
	}
	return folded.String()
}
