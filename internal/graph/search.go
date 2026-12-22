package graph

import (
	"context"
	"fmt"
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

// SearchResult is one symbol match.
type SearchResult struct {
	NodeID        string
	fileHash      string
	Name          string
	QualifiedName string
	Kind          string
	Language      string
	Path          string
	Signature     string
	Line          int
	Score         float64 // higher = more relevant
}

// Ref returns a versioned handle accepted by LookupSnippet.
func (r SearchResult) Ref() string { return symbolRef(r.NodeID, r.fileHash) }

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
	if prose {
		lex, err = e.conceptSearch(ctx, worktree, parseConcept(query), kind, lang, limit)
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
		return e.mergeCandidates(ctx, worktree, candidateSymbols, lex, kind, lang, limit)
	}

	if e.emb == nil {
		lex = reorderByValue(lex, nil)
	} else {
		// Optional vector tier (set only under -tags ORT). Best-effort.
		vec, verr := e.vectorPass(ctx, worktree, query, kind, lang, limit*3)
		if verr != nil {
			vec = nil
		}
		lex = mergeHybrid(lex, vec, limit)
	}
	// Exact spelling takes priority even for a stopword, an uncommon
	// receiver or a definition that only appears in a test. Keep scope
	// containers such as Rust impl blocks after navigable definitions.
	if len(literal) > 0 {
		lex = demoteNamespaces(append(literal, lex...))
	}
	return dedupBySymbol(lex, limit), nil
}

// mergeCandidates fuses the candidate exact-name and identifier-split passes above
// the natural-language lexical list, then dedups by name. The exact pass leads
// (its hits are the agent's guesses landing precisely), the split pass ranks above
// plain lexical, and lexical backfills the remaining page.
func (e *Engine) mergeCandidates(ctx context.Context, worktree string, candidates []string, lex []SearchResult, kind, lang string, limit int) ([]SearchResult, error) {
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
	return dedupBySymbol(reorderByValue(fused, protect), limit), nil
}

// reorderByValue applies the search-ranking demotions in priority order, sinking
// less-navigable matches below the implementation an LLM almost always wants:
//
//	product code  >  tests  >  generated code  >  namespace containers
//
// Each tier is a stable partition (relative order preserved, nothing dropped), so
// recall is intact and a query whose only matches are tests/generated/namespaces
// is left untouched. protect holds the agent's exact candidate_symbols, which are
// never demoted out of the test/generated tiers. The composition order is inside
// out: demoteTests runs first so tests land above generated; demoteNamespaces runs
// last so containers settle at the very bottom.
func reorderByValue(in []SearchResult, protect map[string]bool) []SearchResult {
	return demoteNamespaces(demoteGenerated(demoteTests(in, protect), protect))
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
	lex = reorderByValue(lex, nil)
	vec = reorderByValue(vec, nil)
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

// ftsPass runs one FTS5 MATCH against the named virtual table (a trusted
// constant — never user input), joining back to nodes/files, scoped to worktree
// and optional kind/language, ordered by bm25 (most relevant first). bm25 is
// negative, so ORDER BY score ASC puts the best match first; the sign is flipped
// on the way out so callers see higher = better.
func (e *Engine) ftsPass(ctx context.Context, table, match, worktree, kind, lang string, limit int) ([]SearchResult, error) {
	if table == "nodes_fts_stem" {
		match = "{name qualified_name} : (" + match + ")"
	}
	args := []any{match, worktree}
	sql := fmt.Sprintf(`
SELECT n.id, n.name, n.qualified_name, n.kind, f.language, f.path, n.start_line,
       f.content_hash, n.signature,
       bm25(%[1]s) AS score
  FROM %[1]s
  JOIN nodes n ON n.id = %[1]s.node_id
  JOIN files f ON f.id = n.file_id
 WHERE %[1]s MATCH ? AND f.worktree = ?`, table)
	if kind != "" {
		sql += " AND n.kind = ?"
		args = append(args, kind)
	}
	if lang != "" {
		sql += " AND f.language = ?"
		args = append(args, lang)
	}
	// Equal bm25 scores (e.g. one class split across partial-class files, all
	// with identical FTS text) would otherwise come back in FTS rowid order —
	// insertion order, which permutes across reindexes of an unchanged repo.
	sql += " ORDER BY score ASC, f.path, " + nodeOrderSQL + " LIMIT ?"
	args = append(args, limit)

	rows, err := e.st.DB.QueryContext(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SearchResult
	for rows.Next() {
		var r SearchResult
		var bm float64
		if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind,
			&r.Language, &r.Path, &r.Line, &r.fileHash, &r.Signature, &bm); err != nil {
			return nil, err
		}
		r.Score = -bm // flip sign so higher = better
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}
