// Package retrieval compares supporting source passages independently of
// the request transport, storage and output encoding.
package retrieval

import (
	"iter"
	"math/bits"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/terms"
)

// Query keeps the question separate from the names already resolved by
// the caller. Repeating an exact name in every candidate isn't new support.
type Query struct {
	task      string
	residual  []string
	constants []string
	phrases   terms.Phrases
	numbers   coverage
	explain   bool
}

// Interpret builds a bounded lexical view for source selection. A number
// such as a status code can be the most discriminating part of a question.
func Interpret(task string, resolved []string) Query {
	q := Query{task: task}
	task = terms.Focus(task)
	if len(resolved) == 0 {
		task, q.explain = terms.Explanation(task)
	}
	task = graph.WithoutSubjects(task, resolved)
	for raw, numeric := range evidenceWords(task, terms.CodeWords(task)) {
		word := strings.ToLower(raw)
		if len(word) > 64 || terms.IsPromptWord(word) || slices.Contains(q.residual, word) {
			continue
		}
		if numeric {
			q.numbers |= 1 << len(q.residual)
		} else if len(raw) >= 2 && raw != word && strings.ToUpper(raw) == raw {
			q.constants = append(q.constants, raw)
		}
		q.residual = append(q.residual, word)
		if len(q.residual) == 32 {
			break
		}
	}
	if q.explain && !q.HasNumber() {
		q.phrases = terms.QuestionPhrases(task, q.residual)
	}
	return q
}

// Keep a number intact across decimal separators. A digit inside
// an identifier or part of a longer literal does not establish that
// the requested value occurs in a statement.
func evidenceWords(text string, parts iter.Seq2[int, string]) iter.Seq2[string, bool] {
	return func(yield func(string, bool) bool) {
		through := 0
		for i, word := range parts {
			if i < through {
				continue
			}
			first, _ := utf8.DecodeRuneInString(word)
			numeric := unicode.IsNumber(first) && strings.IndexFunc(word, unicode.IsLetter) < 0
			if numeric {
				through = numberEnd(text, i+len(word))
				before, bw := utf8.DecodeLastRuneInString(text[:i])
				after, _ := utf8.DecodeRuneInString(text[through:])
				if unicode.IsLetter(before) || unicode.IsLetter(after) {
					continue
				}
				if before == '-' && i > bw {
					prev, _ := utf8.DecodeLastRuneInString(text[:i-bw])
					if unicode.IsLetter(prev) {
						continue
					}
				}
				word = text[i:through]
			}
			if !yield(terms.SingularAcronym(word), numeric) {
				return
			}
		}
	}
}

// Extend the first run of digits only across dots followed by more digits.
func numberEnd(text string, end int) int {
	for end < len(text) && text[end] == '.' {
		next := end + 1
		for _, r := range text[next:] {
			if !unicode.IsNumber(r) {
				break
			}
			next += utf8.RuneLen(r)
		}
		if next == end+1 {
			break
		}
		end = next
	}
	return end
}

// Each bit is one distinct query word. Coverage is a proxy for relevance,
// never a claim that the question has been answered.
type coverage uint32

func (c coverage) count() int { return bits.OnesCount32(uint32(c)) }

// An explicit numeric constraint (e.g. a status code) is stronger
// evidence than one more ordinary word in a long definition.
func (q Query) support(mask coverage) int {
	return mask.count() + (mask & q.numbers).count()
}

type matcher struct {
	Query
	cache map[string]coverage
}

func (m matcher) match(text string) coverage {
	if len(m.residual) == 0 {
		return 0
	}
	var result coverage
	for raw, numeric := range evidenceWords(text, terms.IndexWords(text)) {
		if len(raw) > 64 {
			continue
		}
		word := strings.ToLower(raw)
		mask, found := m.cache[word]
		if !found {
			for i, term := range m.residual {
				if term == word || !numeric && graph.MatchesTerm(term, word, m.explain) {
					mask |= 1 << i
				}
			}
			m.cache[word] = mask
		}
		result |= mask
	}
	for i, term := range m.residual {
		if result&(1<<i) == 0 && graph.MatchesSyntaxLiteral(term, text) {
			result |= 1 << i
		}
	}
	return result
}

// HasNumber reports a standalone numeric literal in the residual question.
func (q Query) HasNumber() bool { return q.numbers != 0 }

// Residual returns a bounded query after removing the resolved subject
// and common prompt words. Keep the original question for ordinary search.
func (q Query) Residual() string { return strings.Join(q.residual, " ") }
