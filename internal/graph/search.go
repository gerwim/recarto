package graph

import (
	"context"
	"math"
	"strings"
	"unicode"
)

// Lexical fusion tuning. The exact (unicode61) primary pass carries full weight;
// the porter, synonym and trigram broadeners are consulted only when the primary
// pass underfills, so they recover recall on hard queries without ever
// displacing precise matches on easy ones. triMinTermLen keeps very short,
// ubiquitous terms out of the substring pass.
const (
	exactWeight   = 1.0
	porterWeight  = 0.6
	synonymWeight = 0.4
	trigramWeight = 0.25
	triMinTermLen = 4
)

// Candidate-symbol fusion weights. When the LLM supplies candidate_symbols (the
// identifier names it expects), an exact name/qualified-name match is the highest
// possible signal — the model's guess landing precisely — so it outranks every
// lexical pass; an identifier-split match on the guesses ranks just above plain
// natural-language lexical hits.
const (
	candidateExactWeight = 2.0
	candidateSplitWeight = 1.2
)

// vecReserveNum/vecReserveDen reserve a minority share of the result page for the
// vector tier (here 2/5). Lexical still owns the majority of slots and all the top
// positions — so keyword queries never regress — but the reserved tail guarantees
// the semantic neighbourhood a foothold even when the lexical pass overfills the
// page with weak token matches (e.g. a "options"/"state" query that returns a full
// page of incidental name hits). Without a reserve, lexical starves the vector
// tier of every slot and concept recall collapses to zero.
const (
	vecReserveNum = 2
	vecReserveDen = 5
)

type matchOrigin uint8

const (
	rankedMatch matchOrigin = iota
	explicitMatch
	definitionMatch
)

// SearchResult is one symbol match.
type SearchResult struct {
	NodeID        string
	fileHash      string
	origin        matchOrigin
	isTest        bool
	Name          string
	QualifiedName string
	Kind          string
	Language      string
	Path          string
	Signature     string
	Line          int
	Score         float64 // higher = more relevant
	// Direct type questions distinguish resolved links from a base
	// spelling without an indexed target.
	Relation string // extends or implements
	Match    string // name, methods, pointer_methods, or empty for a resolved edge
}

// NameOnly reports a hierarchy match with no known base definition.
func (r SearchResult) NameOnly() bool { return r.Match == "name" }

// Ref returns a versioned handle accepted by LookupSnippet.
func (r SearchResult) Ref() string { return symbolRef(r.NodeID, r.fileHash) }

// IsTest includes both test files and test declarations inside source files.
func (r SearchResult) IsTest() bool { return r.isTest || isTestPath(r.Path) }

// DirectMatch reports whether this hit came from an explicit name with
// priority over ranked results. Multi-repo callers can merge those hits
// without reinterpreting a prompt or comparing scores across indexes.
func (r SearchResult) DirectMatch() bool { return r.origin != rankedMatch }

// DefinitionMatch marks an explicit definition question with an exact
// answer. Related suggestions from another repo can then be omitted.
func (r SearchResult) DefinitionMatch() bool { return r.origin == definitionMatch }

// Search returns symbols matching query, scoped to worktree and optionally
// filtered by kind and language. Plain identifiers use the name indexes.
// Multiword queries search a richer document and rerank a small candidate set.
func (e *Engine) Search(ctx context.Context, worktree, query, kind, lang string, limit int) ([]SearchResult, error) {
	return e.SearchGuided(ctx, worktree, query, nil, kind, lang, limit)
}

// SearchGuided is Search with optional candidate_symbols: the identifier names an
// LLM expects to exist for the concept in query. They drive two high-priority
// lexical passes — exact name/qualified-name equality, then identifier-split FTS —
// fused ABOVE the natural-language passes, so a concept query the agent annotated
// with the right names surfaces those symbols even when the prose shares no tokens
// with them. With no candidates the behaviour is identical to Search.
func (e *Engine) SearchGuided(ctx context.Context, worktree, query string, candidateSymbols []string, kind, lang string, limit int) ([]SearchResult, error) {
	if limit <= 0 {
		limit = DefaultSearchLimit
	}
	// A MATCH on a common word can visit every matching row when a filter
	// excludes the entire corpus. Rule out missing languages before any pass.
	if lang != "" {
		ok, err := e.hasLanguage(ctx, worktree, lang)
		if err != nil {
			return nil, err
		}
		if !ok {
			_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
			return []SearchResult{}, nil
		}
	}
	query = strings.TrimSpace(query)
	limit = min(limit, math.MaxInt/3) // overfetch for fusion without overflowing
	var literal []SearchResult
	prose := strings.IndexFunc(query, unicode.IsSpace) >= 0
	if query != "" && !prose {
		query = canonicalSymbol(strings.TrimSuffix(query, "()"))
		var err error
		literal, err = e.lookup(ctx, worktree, nameLookup{
			names: []string{query}, suffixes: true, kind: kind, lang: lang,
		}, limit)
		if err != nil {
			return nil, err
		}
		if len(literal) >= limit && len(candidateSymbols) == 0 && !containerKinds[literal[limit-1].Kind] {
			_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
			return literal, nil
		}
	}
	var lex []SearchResult
	var err error
	var concept conceptQuery
	if prose {
		concept = parseConcept(query)
		lex, err = e.searchDescription(ctx, worktree, concept, kind, lang, limit)
	} else {
		lex, err = e.lexicalSearch(ctx, worktree, query, kind, lang, limit)
	}
	if err != nil {
		return nil, err
	}
	_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)

	// Candidate symbols are a stronger, agent-supplied signal than the dormant
	// vector tier, so when they are present they replace it: the candidate path
	// fuses its own passes with the lexical tier and returns, intentionally
	// skipping the embedder branch below.
	if len(candidateSymbols) > 0 {
		if len(literal) > 0 {
			lex = dedupBySymbol(append(literal, lex...), limit*3)
		}
		return e.mergeCandidates(ctx, worktree, candidateSymbols, lex, kind, lang, limit, concept.intent)
	}

	if concept.hints.TypeQuestion() || len(lex) > 0 && lex[0].DefinitionMatch() {
		return lex, nil
	}
	if !prose {
		lex = concept.intent.order(lex, nil)
	}
	if e.emb != nil {
		// Optional vector tier (set only under -tags ORT). Best-effort.
		vec, verr := e.vectorPass(ctx, worktree, query, kind, lang, limit*3)
		if verr != nil {
			vec = nil
		}
		lex = mergeHybrid(lex, concept.intent.order(vec, nil), limit)
	}
	// Exact spelling takes priority even for a stopword, an uncommon
	// receiver or a definition that only appears in a test. Keep scope
	// containers such as Rust impl blocks after navigable definitions.
	if len(literal) > 0 {
		lex = demoteNamespaces(append(literal, lex...))
	}
	return dedupBySymbol(lex, limit), nil
}

// A change description can name the exact definition while discussing
// behavior that has not been implemented yet. Do the name lookup before
// ranking, independently of the question's term limit and relevance floor.
// Unlike candidate_symbols, a mention in a request for tests should not
// push the implementation ahead of those tests.
func (e *Engine) searchDescription(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]SearchResult, error) {
	hints := q.hints
	if hints.TypeQuestion() {
		return e.typeMatches(ctx, worktree, hints, kind, lang, limit, true)
	}
	if hints.Definition {
		hits, named, err := e.taskDeclarations(ctx, worktree, hints, kind, lang)
		if err != nil {
			return nil, err
		}
		if !named {
			return e.conceptSearch(ctx, worktree, q, kind, lang, limit)
		}
		for i := range hits {
			hits[i].origin = definitionMatch
		}
		return dedupBySymbol(hits, limit), nil
	}
	if len(hints.Names) == 0 {
		return e.conceptSearch(ctx, worktree, q, kind, lang, limit)
	}
	anchors, err := e.lookup(ctx, worktree, nameLookup{names: hints.Names, suffixes: true, kind: kind, lang: lang}, limit)
	if err != nil {
		return nil, err
	}
	for i, h := range anchors {
		if q.intent.priority(h) != 0 {
			anchors[i].origin = rankedMatch
		}
	}
	ranked, err := e.conceptSearch(ctx, worktree, q, kind, lang, limit)
	if err != nil {
		return nil, err
	}
	hits := q.intent.order(append(anchors, ranked...), nil)
	return dedupBySymbol(hits, limit*3), nil
}

// mergeCandidates fuses the candidate exact-name and identifier-split passes above
// the natural-language lexical list, then dedups by name. The exact pass leads
// (its hits are the agent's guesses landing precisely), the split pass ranks above
// plain lexical, and lexical backfills the remaining page.
func (e *Engine) mergeCandidates(ctx context.Context, worktree string, candidates []string, lex []SearchResult, kind, lang string, limit int, intent searchIntent) ([]SearchResult, error) {
	fetch := limit * 3
	exact, err := e.lookup(ctx, worktree, nameLookup{
		names: candidates, suffixes: true, fold: true, kind: kind, lang: lang,
	}, fetch)
	if err != nil {
		return nil, err
	}
	var split []SearchResult
	if terms := baseTerms(strings.Join(candidates, " ")); len(terms) > 0 {
		split, err = e.ftsPass(ctx, "nodes_fts", orMatch(terms), worktree, kind, lang, fetch)
		if err != nil {
			return nil, err
		}
	}
	fused := fuseResults(
		rankedList{weight: candidateExactWeight, results: exact},
		rankedList{weight: candidateSplitWeight, results: split},
		rankedList{weight: exactWeight, results: lex},
	)
	// Sink generated-file matches below hand-written ones, but never demote a
	// symbol whose name is one of the agent's exact candidate guesses — that
	// precise landing is the strongest signal we have, generated or not.
	protect := make(map[string]bool, len(exact))
	for _, hit := range exact {
		protect[strings.ToLower(hit.Name)] = true
	}
	return dedupBySymbol(intent.order(fused, protect), limit), nil
}

// mergeHybrid fuses the lexical and vector tiers with a reserved tail. Lexical
// fills the non-reserved majority first, so its precise hits keep the top
// positions (hybrid never regresses a keyword query); the vector tier then fills
// the reserved tail with concept matches the lexical pass missed; finally any
// reserve the vector tier left unused is backfilled with more lexical. Dedup is by
// symbol identity throughout (see symbolKey) so the same node reappearing across
// tiers folds while distinct same-named symbols survive. With no vector candidates
// this degrades to a plain lexical dedup.
func mergeHybrid(lex, vec []SearchResult, limit int) []SearchResult {
	if len(vec) == 0 {
		return dedupBySymbol(lex, limit)
	}
	lexCap := limit - limit*vecReserveNum/vecReserveDen
	capacity := min(limit, len(lex)+len(vec))
	seen := make(map[string]bool, capacity)
	out := make([]SearchResult, 0, capacity)
	push := func(rs []SearchResult, cap int) {
		for _, r := range rs {
			if len(out) >= cap {
				return
			}
			k := symbolKey(r)
			if seen[k] {
				continue
			}
			seen[k] = true
			out = append(out, r)
		}
	}
	push(lex, lexCap) // lexical majority + all top positions
	push(vec, limit)  // vector fills the reserved tail
	push(lex, limit)  // backfill if the vector tier underfilled its reserve
	return out
}

// symbolKey identifies a result by the symbol it points at, not by its bare name.
// The qualified name (Namespace.Type.Method) distinguishes the genuinely different
// symbols that share a short name — App.Alpha.Process vs App.Beta.Process, or the
// 298 distinct ExecuteAsync methods across a large codebase — so a "find all
// definitions of X" lookup surfaces every one instead of collapsing to a single
// entry. The path component keeps distinct top-level symbols apart when the
// language gives no qualifier (qualified name == bare name); overloads within one
// type (same qualified name, same file) still fold to one navigable target. Keys
// are case-sensitive, like the names: Python's Grid.cell method and Grid.Cell
// class are two symbols.
func symbolKey(r SearchResult) string {
	// A container (namespace) is one logical scope re-declared once per file. Its
	// QualifiedName == Name, so it would otherwise fall to the path-keyed branch
	// and survive as N distinct rows. Key it by name alone so the per-file
	// declarations fold to a single entry (see containerKinds / demoteNamespaces).
	if containerKinds[r.Kind] {
		return "c\x00" + r.Name
	}
	if r.QualifiedName != "" && r.QualifiedName != r.Name {
		return "q\x00" + r.QualifiedName
	}
	return "n\x00" + r.Name + "\x00" + r.Path
}

// dedupBySymbol collapses results that point at the same symbol (see symbolKey),
// keeping the first (best-ranked) occurrence, and truncates to limit. This folds
// the same node reappearing across FTS passes and true overloads within a type,
// while preserving the distinct same-named symbols that a bare-name dedup would
// have hidden.
func dedupBySymbol(in []SearchResult, limit int) []SearchResult {
	limit = min(max(0, limit), len(in))
	seen := make(map[string]bool, limit)
	out := make([]SearchResult, 0, limit)
	for _, r := range in {
		if len(out) >= limit {
			break
		}
		k := symbolKey(r)
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, r)
	}
	return out
}

// lexicalSearch is the FTS tier: a precise exact (unicode61) pass over the
// identifier-split content, broadened only when it underfills with a
// porter-stemmed pass (morphology), a synonym-expanded pass (abbreviations) and a
// trigram pass (substring / near-miss), all fused UNDER the exact pass's weight
// so precise hits stay on top. It returns up to limit*3 candidates (the caller
// truncates to the page size) so the optional vector tier has room to fuse.
func (e *Engine) lexicalSearch(ctx context.Context, worktree, query, kind, lang string, limit int) ([]SearchResult, error) {
	fetch := limit * 3
	base := baseTerms(query)

	primary, err := e.ftsPass(ctx, "nodes_fts", orMatch(base), worktree, kind, lang, fetch)
	if err != nil {
		return nil, err
	}
	// Strong result set: return it as-is (still up to `fetch` exact matches).
	// Broadening would only dilute the top of a query that already matched well.
	if len(primary) >= limit {
		return primary, nil
	}

	lists := []rankedList{{weight: exactWeight, results: primary}}

	stem, err := e.ftsPass(ctx, "nodes_fts_stem", orMatch(base), worktree, kind, lang, fetch)
	if err != nil {
		return nil, err
	}
	lists = append(lists, rankedList{weight: porterWeight, results: stem})

	if syn := withSynonyms(base); len(syn) > len(base) {
		synRes, err := e.ftsPass(ctx, "nodes_fts_stem", orMatch(syn), worktree, kind, lang, fetch)
		if err != nil {
			return nil, err
		}
		lists = append(lists, rankedList{weight: synonymWeight, results: synRes})
	}
	if triTerms := minLen(base, triMinTermLen); len(triTerms) > 0 {
		triRes, err := e.ftsPass(ctx, "nodes_fts_tri", orMatch(triTerms), worktree, kind, lang, fetch)
		if err != nil {
			return nil, err
		}
		lists = append(lists, rankedList{weight: trigramWeight, results: triRes})
	}
	return fuseResults(lists...), nil
}
