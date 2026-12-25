package terms

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Phrases groups the endings of short phrases by their first word.
// Both ends must be distinct search terms. The intervening words may
// include prepositions and other words normally discarded in search.
type Phrases map[string][]string

// QuestionPhrases retains four to six consecutive words. Bound the work
// even for questions containing long logs or many repeated words.
func QuestionPhrases(question string, terms []string) Phrases {
	if len(terms) < 2 {
		return nil
	}
	var fields []string
	for word := range strings.FieldsSeq(question) {
		if len(word) > 64 || len(fields) == 32 {
			break
		}
		fields = append(fields, strings.ToLower(word))
	}
	var phrases Phrases
	for i, first := range fields {
		if !slices.Contains(terms, first) {
			continue
		}
		for j := i + 3; j < min(i+6, len(fields)); j++ {
			last := strings.TrimRight(fields[j], ",.!?:;")
			if first == last || !slices.Contains(terms, last) {
				continue
			}
			if phrases == nil {
				phrases = make(Phrases)
			}
			phrases[first] = append(phrases[first], " "+strings.Join(fields[i+1:j], " ")+" "+last)
			break
		}
	}
	return phrases
}

// Match reports whether any phrase is present in the given text.
func (p Phrases) Match(text string) bool {
	if len(p) == 0 {
		return false
	}
	for i, word := range CodeWords(text) {
		if p.At(text, i, word) {
			return true
		}
	}
	return false
}

// At checks a word already encountered in the source scan. Allow an
// interpolation to end after the first word, as in "{item} is in use".
// Keep the full phrase on one line and respect identifier boundaries.
func (p Phrases) At(text string, start int, word string) bool {
	if len(word) > 64 {
		return false
	}
	tails := p[strings.ToLower(word)]
	if len(tails) == 0 {
		return false
	}
	before, _ := utf8.DecodeLastRuneInString(text[:start])
	if identifierRune(before) {
		return false
	}
	rest := strings.TrimPrefix(text[start+len(word):], "}")
	for _, tail := range tails {
		if len(rest) < len(tail) || !strings.EqualFold(rest[:len(tail)], tail) {
			continue
		}
		after, _ := utf8.DecodeRuneInString(rest[len(tail):])
		if !identifierRune(after) {
			return true
		}
	}
	return false
}

func identifierRune(r rune) bool {
	return r == '_' || unicode.IsLetter(r) || unicode.IsNumber(r)
}
