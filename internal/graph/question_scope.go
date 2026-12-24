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
	for field := range strings.FieldsFuncSeq(q.text, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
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
	if !ordinary || !q.hints.unscoped(q.intent) || len(q.hints.Names) != 0 ||
		len(q.words) < 5 || len(q.words) == maxConceptTerms || len(hits) < conceptWindow {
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
// gaps account for at least a quarter of the question's content.
func (q conceptQuery) unrelatedScope(ctx context.Context, c store.Conn, wt string, hits []conceptHit) (bool, error) {
	lexical := newConceptRanker(q, nil)
	minimum := (len(q.words) + 3) / 4
	missing := topicWords(1<<len(q.words)-1) &^ lexical.matching(searchWords(filepath.Base(wt), 16))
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
