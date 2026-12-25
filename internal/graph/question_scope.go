package graph

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/terms"
)

// A backend or format named inside a question can distinguish otherwise
// identical operations. A name is a reason to require support somewhere
// in the checkout, never a reason to infer that a particular hit uses it.
// The second result marks ordinary questions eligible for scope checks,
// including questions without a capitalized name.
func (q conceptQuery) scopeNames() (names []string, eligible bool) {
	h := q.hints
	if !q.question || !processQuestion.MatchString(q.text) || len(q.words) < 3 || q.intent == testSearch ||
		len(q.files) > 0 || len(h.Files) > 0 || h.WantsTests || h.Definition || h.TypeQuestion() || h.Direction != "" ||
		len(h.Names) > 0 && !h.topicName {
		return nil, false
	}

	// Source word postings omit tests and fixtures, including when a
	// test mention is too indirect to change the requested search order.
	if slices.Contains(q.words, "tests") || slices.Contains(q.words, "test") {
		return nil, false
	}

	var ordinary bool
	sentenceStart := true
	for i := 0; i < len(q.text); {
		r, width := utf8.DecodeRuneInString(q.text[i:])
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) {
			if r == '.' || r == '?' || r == '!' || r == '\n' {
				sentenceStart = true
			}
			i += width
			continue
		}
		end := i + width
		for end < len(q.text) {
			next, w := utf8.DecodeRuneInString(q.text[end:])
			if !unicode.IsLetter(next) && !unicode.IsNumber(next) {
				break
			}
			end += w
		}
		field := q.text[i:end]
		i = end
		atStart := sentenceStart
		sentenceStart = false
		if len(field) > 64 {
			continue
		}
		raw := terms.SingularAcronym(field)
		word := strings.ToLower(raw)
		// Alternatives, exclusions and examples need not be implemented.
		switch word {
		case "or", "without", "not", "except", "instead", "like":
			return nil, false
		}
		if raw == word {
			ordinary = ordinary || slices.Contains(q.words, word)
			continue
		}
		// Sentence-initial capitalization and prose calendar examples do
		// not name a required technology or subsystem.
		if atStart && sentenceCapitalized(raw) || isCalendarWord(word) {
			ordinary = ordinary || slices.Contains(q.words, word)
			continue
		}
		if utf8.RuneCountInString(raw) < 3 || slices.Contains(names, raw) {
			continue
		}
		if slices.ContainsFunc(queryWords(raw, maxConceptTerms), func(part string) bool { return slices.Contains(q.words, part) }) {
			names = append(names, raw)
			if len(names) == maxConceptTerms {
				return nil, false
			}
		}
	}
	// In a title-cased question capital letters do not mark a name.
	if !ordinary {
		return nil, false
	}
	return names, true
}

func (q conceptQuery) missingScope(ctx context.Context, c store.Conn, wt string, hits []conceptHit) (bool, error) {
	root := filepath.Base(wt)
	names, ordinary := q.scopeNames()
	for _, raw := range names {
		name := strings.ToLower(raw)
		if strings.EqualFold(root, name) || slices.Contains(searchWords(root, 16), name) {
			continue
		}
		// A compound can appear as one word or several. Any part, including
		// a known code abbreviation, leaves room for the original ranking.
		query := sourceWordQuery(name)
		for _, part := range queryWords(raw, maxConceptTerms) {
			if part != name {
				query += " OR " + sourceWordQuery(part)
			}
		}
		found, err := sourceTermExists(ctx, c, wt, query)
		if err != nil {
			return false, err
		}
		if found || mentionedInDeclarations(raw, hits) {
			continue
		}
		// A question can name a language or shared runtime family (such as
		// JavaScript in a TypeScript repository). An interrupted backfill
		// also makes a missing posting inconclusive.
		langs := languageFamily(name)
		args := make([]any, 0, 1+len(langs))
		args = append(args, wt)
		for _, l := range langs {
			args = append(args, l)
		}
		err = c.QueryRowContext(ctx, `SELECT EXISTS(
            SELECT 1 FROM files WHERE worktree=?
            AND (language IN (`+placeholders(len(langs))+`) OR source_rowid IS NULL OR refresh_terms<>0))`, args...).Scan(&found)
		if err != nil {
			return false, err
		}
		if !found {
			return true, nil
		}
	}
	if !ordinary || !q.hints.unscoped(q.intent) || len(q.hints.Names) != 0 ||
		len(q.words) < 5 || len(q.words) == maxConceptTerms || len(hits) < conceptWindow ||
		hasMultipleSentences(q.text) {
		return false, nil
	}
	return q.unrelatedScope(ctx, c, wt, hits)
}

func sourceTermExists(ctx context.Context, c store.Conn, wt, query string) (bool, error) {
	var found bool
	err := c.QueryRowContext(ctx, `SELECT EXISTS(
            SELECT 1 FROM source_fts t CROSS JOIN files f ON f.source_rowid=t.rowid
            WHERE source_fts MATCH ? AND f.worktree=?)`, query, wt).Scan(&found)
	return found, err
}

// Common verbs and a shared noun can fill the lexical window for a
// question about an unrelated activity. Allow a paraphrased phrase or
// a few unmatched words in a detailed question. Only abstain if separate
// gaps account for roughly a third of the question's content.
func (q conceptQuery) unrelatedScope(ctx context.Context, c store.Conn, wt string, hits []conceptHit) (bool, error) {
	lexical := newConceptRanker(q, nil)
	minimum := max(2, (len(q.words)+1)/3)
	missing := topicWords(1<<len(q.words)-1) &^ lexical.matching(searchWords(filepath.Base(wt), 16))
	for i, word := range q.words {
		if isDigits(word) || narrativeWord(word) {
			missing &^= 1 << i
		}
	}
	for i := range hits {
		if missing.count() < minimum {
			return false, nil
		}
		h := &hits[i]
		b := lexical.describe(h)
		// A question may describe an outcome in unfamiliar words while
		// naming the operation. Keep a leading compound name when its
		// documentation independently confirms another topic.
		if i < questionPage && !h.result.IsTest() && b.nameSupport == 1 &&
			b.name.count() >= 2 && b.doc&^b.scope != 0 {
			return false, nil
		}
		missing &^= b.scope | b.doc | lexical.matching(strings.Fields(h.declaration))
	}
	for i, word := range q.words {
		if missing.count() < minimum {
			return false, nil
		}
		if missing&(1<<i) == 0 {
			continue
		}
		found, err := sourceTermExists(ctx, c, wt, sourceWordQuery(word))
		if err != nil {
			return false, err
		}
		if found {
			missing &^= 1 << i
		}
	}
	// Each bit records one query word. Count the first bit of each run.
	starts := missing &^ (missing << 1)
	if starts.count() < 2 || missing.count() < minimum {
		return false, nil
	}
	// A language name or an incomplete posting list makes the apparent
	// gap inconclusive. Keep the existing ranking in either case.
	args := []any{wt}
	for i, word := range q.words {
		if missing&(1<<i) != 0 {
			args = append(args, word)
		}
	}
	var uncertain bool
	err := c.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM files WHERE worktree=?
		AND (source_rowid IS NULL OR refresh_terms<>0 OR language IN (`+placeholders(len(args)-1)+`)))`, args...).Scan(&uncertain)
	return !uncertain, err
}

// Preserve declarations from large files and expanded abbreviations,
// e.g. a reference to JWT can be spelled JsonWebToken in source.
func mentionedInDeclarations(raw string, hits []conceptHit) bool {
	name := strings.ToLower(raw)
	acronym := strings.ToUpper(raw) == raw
	for i := range hits {
		h := &hits[i]
		for _, s := range []string{h.result.Name, h.result.QualifiedName, h.location, h.declaration, h.documentation} {

			var initials strings.Builder
			for _, w := range terms.CodeWords(s) {
				if strings.EqualFold(terms.SingularAcronym(w), name) {
					return true
				}
				if acronym {
					first, _ := utf8.DecodeRuneInString(w)
					initials.WriteRune(unicode.ToLower(first))
				}
			}
			if acronym && strings.Contains(initials.String(), name) {
				return true
			}
		}
	}
	return false
}

func sentenceCapitalized(word string) bool {
	first, width := utf8.DecodeRuneInString(word)
	if !unicode.IsUpper(first) {
		return false
	}
	for _, r := range word[width:] {
		if unicode.IsUpper(r) {
			return false
		}
	}
	return true
}

func isCalendarWord(word string) bool {
	switch word {
	case "monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday",
		"january", "february", "march", "april", "may", "june",
		"july", "august", "september", "october", "november", "december":
		return true
	}
	return false
}

func languageFamily(name string) []string {
	switch name {
	case "javascript", "typescript":
		return []string{"javascript", "typescript", "tsx"}
	case "c", "cpp":
		return []string{"c", "cpp"}
	case "csharp":
		return []string{"csharp"}
	default:
		return []string{name}
	}
}

// Mixed-case language names like JavaScript and TypeScript split into
// unrelated common words ("java"+"script", "type"+"script") that consume
// concept slots and penalize balance. Once scope verification confirms the
// worktree itself uses that language family and no retrieved declaration
// literally names the language, drop the prose language mention from q.words.
func (q conceptQuery) withoutProseLanguage(ctx context.Context, c store.Conn, wt string, hits []conceptHit) (conceptQuery, bool) {
	if !q.openQuestion() || !q.hints.topicName || len(q.hints.Names) != 1 {
		return q, false
	}
	name := strings.ToLower(q.hints.Names[0])
	switch name {
	case "javascript", "typescript":
	default:
		return q, false
	}
	for i := range hits {
		h := &hits[i]
		if strings.Contains(strings.ToLower(h.result.QualifiedName), name) ||
			strings.Contains(strings.ToLower(h.location), name) {
			return q, false
		}
	}
	langs := languageFamily(name)
	args := make([]any, 0, 1+len(langs))
	args = append(args, wt)
	for _, l := range langs {
		args = append(args, l)
	}
	var hasLang bool
	if err := c.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM files WHERE worktree=? AND language IN (`+placeholders(len(langs))+`))`, args...).Scan(&hasLang); err != nil || !hasLang {
		return q, false
	}
	topic := parseConcept(WithoutSubjects(q.text, q.hints.Names))
	if len(topic.words) < 3 || slices.Equal(q.words, topic.words) {
		return q, false
	}
	q.words = topic.words
	return q, true
}

func hasMultipleSentences(text string) bool {
	trimmed := strings.TrimRight(strings.TrimSpace(text), ".?!")
	for i, r := range trimmed {
		switch r {
		case '\n':
			return true
		case '.', '?', '!':
			next, _ := utf8.DecodeRuneInString(trimmed[i+1:])
			if unicode.IsSpace(next) {
				return true
			}
		}
	}
	return false
}

func isDigits(word string) bool {
	if word == "" {
		return false
	}
	for _, r := range word {
		if !unicode.IsDigit(r) {
			return false
		}
	}
	return true
}

func narrativeWord(word string) bool {
	switch word {
	case "someone", "anyone", "everyone", "nobody", "somebody", "anybody",
		"gave", "got", "went", "came", "kept", "keeps", "makes", "made",
		"happens", "happened", "left", "put", "putting", "tried", "turn",
		"turned", "turns", "back", "once", "used", "stops", "stopped":
		return true
	}
	return false
}
