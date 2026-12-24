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
func (q conceptQuery) scopeNames() []string {
	h := q.hints
	if !q.question || !processQuestion.MatchString(q.text) || len(q.words) < 3 || q.intent == testSearch ||
		len(q.files) > 0 || len(h.Files) > 0 || h.WantsTests || h.Definition || h.TypeQuestion() || h.Direction != "" ||
		len(h.Names) > 0 && !h.topicName {
		return nil
	}

	// Source word postings omit tests and fixtures, including when a
	// test mention is too indirect to change the requested search order.
	if slices.Contains(q.words, "tests") || slices.Contains(q.words, "test") {
		return nil
	}

	var names []string
	var ordinary bool
	for field := range strings.FieldsFuncSeq(q.text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		if len(field) > 64 {
			continue
		}
		raw := terms.SingularAcronym(field)
		word := strings.ToLower(raw)
		// Alternatives, exclusions and examples need not be implemented.
		switch word {
		case "or", "without", "not", "except", "instead", "like":
			return nil
		}
		if raw == word {
			ordinary = ordinary || slices.Contains(q.words, word)
			continue
		}
		if utf8.RuneCountInString(raw) < 3 || slices.Contains(names, raw) {
			continue
		}
		if slices.ContainsFunc(queryWords(raw, maxConceptTerms), func(part string) bool { return slices.Contains(q.words, part) }) {
			names = append(names, raw)
			if len(names) == maxConceptTerms {
				return nil
			}
		}
	}
	// In a title-cased question capital letters do not mark a name.
	if !ordinary {
		return nil
	}
	return names
}

func (q conceptQuery) missingScope(ctx context.Context, c store.Conn, wt string, hits []conceptHit) (bool, error) {
	root := filepath.Base(wt)
	for _, raw := range q.scopeNames() {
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
		var found bool
		err := c.QueryRowContext(ctx, `SELECT EXISTS(
            SELECT 1 FROM source_fts t CROSS JOIN files f ON f.source_rowid=t.rowid
            WHERE source_fts MATCH ? AND f.worktree=?)`, query, wt).Scan(&found)
		if err != nil {
			return false, err
		}
		if found || mentionedInDeclarations(raw, hits) {
			continue
		}
		// A question can name a language. An interrupted backfill also
		// makes a missing posting inconclusive.
		err = c.QueryRowContext(ctx, `SELECT EXISTS(
            SELECT 1 FROM files WHERE worktree=?
            AND (language=? OR source_rowid IS NULL OR refresh_terms<>0))`, wt, name).Scan(&found)
		if err != nil {
			return false, err
		}
		if !found {
			return true, nil
		}
	}
	return false, nil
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
