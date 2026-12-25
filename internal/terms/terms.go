// Package terms shares identifier splitting and query vocabulary between
// the code graph, memory retrieval and short excerpts.
package terms

import (
	"iter"
	"unicode"
	"unicode/utf8"
)

// IdentifierChain recognizes a single identifier or a dotted sequence.
// Each component starts with a letter or underscore, and the whole
// spelling must contain a letter so numbers and punctuation do not count.
func IdentifierChain(s string) bool {
	first, letter := true, false
	for _, r := range s {
		switch {
		case unicode.IsLetter(r):
			letter = true
		case r == '_', !first && unicode.IsDigit(r):
		case !first && r == '.':
			first = true
			continue
		default:
			return false
		}
		first = false
	}
	return letter && !first
}

// Separator splits qualified names, paths and snake/kebab case.
func Separator(r rune) bool {
	return r == '_' || r == '-' || r == '.' || r == '/' || unicode.IsSpace(r)
}

// Camel yields the byte offset and original spelling of each component
// of one identifier field. HTTPServer2 becomes HTTP, Server, 2.
func Camel(s string) iter.Seq2[int, string] {
	return parts(s, identifier)
}

// Words also separates punctuation and whitespace in free text.
func Words(s string) iter.Seq2[int, string] {
	return parts(s, freeText)
}

// SingularAcronym drops a written plural only when capitalization supplies
// the evidence. Lowercase words such as "status" and the name "CSS" keep
// their spelling. Apply this after splitting, before case folding.
func SingularAcronym(word string) string {
	if len(word) < 3 || word[len(word)-1] != 's' {
		return word
	}
	stem := word[:len(word)-1]
	count := 0
	for _, r := range stem {
		if !unicode.IsUpper(r) {
			return word
		}
		count++
	}
	if count < 2 {
		return word
	}
	return stem
}

type splitMode int

const (
	identifier splitMode = iota
	freeText
	codeText
)

func parts(s string, mode splitMode) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		start := -1
		var prev rune
		for i, r := range s {
			if mode != identifier && !unicode.IsLetter(r) && !unicode.IsNumber(r) {
				if start >= 0 && !yield(start, s[start:i]) {
					return
				}
				start = -1
				continue
			}
			if start < 0 {
				start = i
			} else if boundary(prev, r, s[i:]) && !(mode == codeText && numberedBoundary(s[start:i], s[i:])) {
				if !yield(start, s[start:i]) {
					return
				}
				start = i
			}
			prev = r
		}
		if start >= 0 {
			yield(start, s[start:])
		}
	}
}

func boundary(prev, cur rune, suffix string) bool {
	if unicode.IsUpper(cur) {
		if unicode.IsLower(prev) {
			return true
		}
		if unicode.IsUpper(prev) {
			// A capital followed by a lowercase letter starts the next
			// component at the end of an acronym run.
			tail := suffix[utf8.RuneLen(cur):]
			next, _ := utf8.DecodeRuneInString(tail)
			// A terminal lowercase s belongs to the acronym (IDs,
			// URLs). Keep splitting HTTPServer and XMLIsReady.
			if next == 's' {
				after, _ := utf8.DecodeRuneInString(tail[1:])
				return unicode.IsLetter(after)
			}
			return unicode.IsLower(next)
		}
	}
	return unicode.IsLetter(prev) != unicode.IsLetter(cur)
}
