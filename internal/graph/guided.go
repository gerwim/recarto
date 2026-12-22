package graph

import (
	"context"
	"slices"
	"strings"
)

// A suggestion and its split identifier tokens are the same evidence.
// Promote one definition per name. Then spend the page on the independent
// query before admitting further overloads and fragment matches.
func (e *Engine) mergeCandidates(ctx context.Context, worktree string, candidates []string, base []SearchResult, kind, lang string, limit int, query conceptQuery) ([]SearchResult, error) {
	q := nameLookup{names: candidates, suffixes: true, fold: true, kind: kind, lang: lang}
	exact, err := e.lookup(ctx, worktree, q, limit*3)
	if err != nil {
		return nil, err
	}
	_, names := q.terms()
	var promoted []SearchResult
	for _, name := range names {
		r, ok := suggestion(name, base, exact)
		if ok {
			promoted = append(promoted, r)
		}
	}
	// A full independent page doesn't need token-level variations of
	// names we already resolved. Retain the original case for splitting.
	var split []SearchResult
	if len(promoted) < len(names) || len(base) < limit {
		split, err = e.candidateFragments(ctx, worktree, candidates, kind, lang, limit*3)
		if err != nil {
			return nil, err
		}
	}
	// Merge exact and split hits before fusion. The same suggestion
	// cannot earn a second vote from its own component words.
	guesses := dedupBySymbol(append(exact, split...), len(exact)+len(split))
	ranked := fuseResults(rankedList{weight: 1.2, results: guesses}, rankedList{weight: 1, results: base})
	protect := make(map[string]bool, len(exact))
	for _, r := range exact {
		protect[strings.ToLower(r.Name)] = true
	}
	ranked = query.intent.order(ranked, protect)
	return guidedPage(promoted, base, ranked, candidates, limit, query), nil
}

func (e *Engine) candidateFragments(ctx context.Context, worktree string, names []string, kind, lang string, limit int) ([]SearchResult, error) {
	terms := baseTerms(strings.Join(names, " "))
	if len(terms) == 0 {
		return nil, nil
	}
	return e.ftsPass(ctx, "nodes_fts", orMatch(terms), worktree, kind, lang, limit)
}

func guidedPage(promoted, base, ranked []SearchResult, candidates []string, limit int, query conceptQuery) []SearchResult {
	var page []SearchResult
	if len(promoted) == 0 && len(ranked) > 0 {
		promoted = ranked[:1]
	}
	// Preserve the independent lead for a prose question. A caller
	// asking for a single name or overriding an intentional test,
	// generated-code or overview preference keeps the explicit lead.
	if len(promoted) > 0 && len(base) > 0 && limit > 1 {
		first, second := promoted[0], base[0]
		if second.DirectMatch() || query.question && !second.OverviewMatch() && query.intent.priority(first) == 0 {
			first, second = second, first
		}
		page = append(page, first, second)
	}
	page = append(page, promoted...)
	if len(ranked) > limit {
		// Prefer independent answers to variations of the same guesses.
		page = append(page, base...)
	}
	page = append(page, ranked...)
	page = dedupBySymbol(demoteNamespaces(page), limit)
	for i := range page {
		if slices.ContainsFunc(candidates, page[i].MatchesName) {
			if page[i].Match == "" && (len(base) == 0 || page[i].NodeID != base[0].NodeID) {
				page[i].Match = "candidate"
			}
			page[i].origin = explicitMatch
		}
		// Scores from different inputs aren't comparable. Expose the
		// reciprocal rank of the final list, never a confidence estimate.
		page[i].Score = 1 / float64(rrfK+i+1)
	}
	return page
}

// Prefer a complete qualified spelling over a matching suffix. Within
// each tier the question can disambiguate identical names across files.
func suggestion(name string, base, exact []SearchResult) (SearchResult, bool) {
	var fallback SearchResult
	for _, group := range [][]SearchResult{base, exact} {
		for _, r := range group {
			if containerKinds[r.Kind] {
				continue
			}
			if strings.EqualFold(r.QualifiedName, name) {
				return r, true
			}
			if fallback.NodeID == "" {
				h := r
				h.Name = strings.ToLower(h.Name)
				h.QualifiedName = strings.ToLower(h.QualifiedName)
				if h.MatchesName(name) {
					fallback = r
				}
			}
		}
	}
	return fallback, fallback.NodeID != ""
}
