package secretfilter

import (
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode/utf8"
)

// Derive the shortcut from each detector itself. A match must contain
// at least one of its literals. Unknown patterns and non-ASCII input
// always take the full path, including Unicode case folding.
var required = func() map[*regexp.Regexp][]string {
	patterns := []*regexp.Regexp{reAnySchemeAuthURL, reBasicHeader, reBearer, reTier2Key}
	for _, rule := range tier1Rules {
		patterns = append(patterns, rule.re)
	}
	out := make(map[*regexp.Regexp][]string, len(patterns))
	for _, pattern := range patterns {
		if tree, err := syntax.Parse(pattern.String(), syntax.Perl); err == nil {
			out[pattern] = literals(tree)
		}
	}
	return out
}()

// In a sequence any required component suffices. For alternatives we
// must cover every branch, including any branch that can be empty.
func literals(r *syntax.Regexp) []string {
	switch r.Op {
	case syntax.OpLiteral:
		for _, ch := range r.Rune {
			if ch >= utf8.RuneSelf {
				return nil
			}
		}
		return []string{strings.ToLower(string(r.Rune))}
	case syntax.OpCapture, syntax.OpPlus:
		return literals(r.Sub[0])
	case syntax.OpConcat:
		// Prefer a discriminating required string over a one-letter
		// common prefix factored out by the regexp parser.
		var best []string
		longest := 0
		for _, sub := range r.Sub {
			words := literals(sub)
			if len(words) == 0 {
				continue
			}
			shortest := len(words[0])
			for _, word := range words[1:] {
				shortest = min(shortest, len(word))
			}
			if shortest > longest {
				best, longest = words, shortest
			}
		}
		return best
	case syntax.OpAlternate:
		var union []string
		for _, sub := range r.Sub {
			words := literals(sub)
			if len(words) == 0 {
				return nil
			}
			union = append(union, words...)
		}
		return union
	}
	return nil
}

// An empty value disables the shortcut. ASCII lowercasing is sufficient
// for both case-sensitive and case-insensitive patterns on ASCII inputs.
type foldedText string

func foldASCII(text string) foldedText {
	for i := 0; i < len(text); i++ {
		if text[i] >= utf8.RuneSelf {
			return ""
		}
	}
	return foldedText(strings.ToLower(text))
}

func (f foldedText) possible(re *regexp.Regexp) bool {
	words := required[re]
	if f == "" || len(words) == 0 {
		return true
	}
	for _, word := range words {
		if strings.Contains(string(f), word) {
			return true
		}
	}
	return false
}

func (f foldedText) matches(re *regexp.Regexp, text string) [][]string {
	if !f.possible(re) {
		return nil
	}
	return re.FindAllStringSubmatch(text, -1)
}
