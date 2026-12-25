package graph

import (
	"cmp"
	"context"
	"slices"
	"strings"
)

// ValueTier ranks a result by how useful it is to open, lower first: 0 product
// code, 1 tests and fixtures, 2 generated code, 3 namespace containers.
func ValueTier(r SearchResult) int {
	tier := implementationSearch.priority(r)
	if tier == 0 && isFixturePath(r.Path) {
		return 1
	}
	return tier
}

// MatchesName checks the spelling accepted by a definition lookup.
// A receiver-qualified suffix must start at a scope boundary.
func (r SearchResult) MatchesName(name string) bool {
	name = canonicalSymbol(strings.TrimSuffix(strings.TrimSpace(name), "()"))
	return name != "" && (r.Name == name || r.QualifiedName == name ||
		strings.Contains(name, ".") && strings.HasSuffix(r.QualifiedName, "."+name))
}

// SymbolsNamed returns the symbols in worktree whose name or qualified name is
// exactly one of names (case-sensitive), one entry per symbol (symbolKey),
// ordered by ValueTier, then path and line; at most limit.
func (e *Engine) SymbolsNamed(ctx context.Context, worktree string, names []string, limit int) ([]SearchResult, error) {
	return e.lookup(ctx, worktree, nameLookup{names: names}, limit)
}

// TaskSymbols retains individual declarations of a named method so
// the agent can select a particular overload. When only a file matches,
// return a compact outline with one row per logical symbol.
func (e *Engine) TaskSymbols(ctx context.Context, worktree string, hints TaskHints, limit int) ([]SearchResult, error) {
	if limit <= 0 {
		return nil, nil
	}
	if hints.TypeQuestion() {
		hits, err := e.typeMatches(ctx, worktree, hints, "", "", limit, false)
		return hints.Filter(hits), err
	}
	hits, named, err := e.taskDeclarations(ctx, worktree, hints, "", "")
	if err != nil {
		return nil, err
	}
	if !named {
		return dedupBySymbol(hits, limit), nil
	}
	return hits[:min(limit, len(hits))], nil
}

// TaskSubjects preserves all explicitly requested names for the evidence
// join. Retain up to two declarations per name from an oversized set so
// ambiguity is visible without letting one overload family crowd out the
// rest. A file-only result retains the normal outline behavior.
func (e *Engine) TaskSubjects(ctx context.Context, worktree string, hints TaskHints, limit int) ([]SearchResult, error) {
	if len(hints.Names) < 2 || hints.TypeQuestion() || limit <= 0 {
		return e.TaskSymbols(ctx, worktree, hints, limit)
	}
	hits, named, err := e.taskDeclarations(ctx, worktree, hints, "", "")
	if err != nil {
		return nil, err
	}
	if !named {
		return dedupBySymbol(hits, limit), nil
	}
	if len(hits) <= max(limit, 2*len(hints.Names)) {
		return hits, nil
	}
	counts := make([]int, len(hints.Names))
	out := hits[:0]
	for _, hit := range hits {
		keep := false
		for i, name := range hints.Names {
			if counts[i] < 2 && hit.MatchesName(name) {
				counts[i]++
				keep = true
			}
		}
		if keep {
			out = append(out, hit)
		}
	}
	return out, nil
}

// taskDeclarations resolves a stated target before any page limit. Return
// file-only rows separately so search never presents them as name matches.
func (e *Engine) taskDeclarations(ctx context.Context, worktree string, h TaskHints, kind, lang string) ([]SearchResult, bool, error) {
	hits, err := e.declarationMatches(ctx, worktree, nameLookup{
		names: h.Names, files: h.Files, suffixes: true, kind: kind, lang: lang,
	})
	hits = h.Filter(hits)
	if err != nil || len(hits) == 0 || !slices.ContainsFunc(h.Names, hits[0].MatchesName) {
		return h.anchors(hits), false, err
	}
	types := make(map[string]bool)
	for _, hit := range hits {
		if typeLikeKinds[hit.Kind] && slices.ContainsFunc(h.Names, hit.MatchesName) {
			types[hit.QualifiedName] = true
		}
	}
	hits = slices.DeleteFunc(hits, func(hit SearchResult) bool {
		return !slices.ContainsFunc(h.Names, hit.MatchesName) || ownedByType(hit.Kind, hit.QualifiedName, types)
	})
	hits = h.anchors(hits)
	if len(hits) == 0 {
		return nil, false, nil
	}
	if h.Definition {
		hits = h.preferDeclarations(hits)
	}
	return hits, true, nil
}

type nameLookup struct {
	names, files []string
	kind, lang   string
	suffixes     bool // accept Type.Method for Namespace.Type.Method
	fold         bool // case-insensitive candidate_symbols
}

func (q nameLookup) terms() (map[string]bool, []string) {
	exact := make(map[string]bool, len(q.names))
	var terms []string
	for _, name := range q.names {
		if q.suffixes {
			name = canonicalSymbol(strings.TrimSpace(name))
		}
		if q.fold {
			name = strings.ToLower(name)
		}
		if name == "" || exact[name] {
			continue
		}
		exact[name] = true
		terms = append(terms, name)
	}
	return exact, terms
}

// Use the B-tree for case-sensitive spellings. For agent-supplied guesses
// the case-folding name index bounds the candidates before Go checks the
// complete spelling. Applying lower() to both node columns scans the graph.
func (q nameLookup) nameCondition(terms []string) (string, []any) {
	if len(terms) == 0 {
		return "", nil
	}
	if q.fold {
		return "n.id IN (SELECT node_id FROM nodes_fts WHERE nodes_fts MATCH ?)", []any{orMatch(terms)}
	}
	if len(terms) == 1 && q.suffixes {
		return literalSymbol(terms[0])
	}
	var vals []any
	for _, name := range terms {
		vals = append(vals, name)
		if i := lastDot(name); q.suffixes && i >= 0 {
			vals = append(vals, name[i+1:])
		}
	}
	in := strings.Repeat("?,", len(vals)-1) + "?"
	return "n.name IN (" + in + ") OR n.qualified_name IN (" + in + ")", append(vals, vals...)
}

func (e *Engine) lookup(ctx context.Context, worktree string, q nameLookup, limit int) ([]SearchResult, error) {
	hits, err := e.declarationMatches(ctx, worktree, q)
	if err != nil {
		return nil, err
	}
	out := dedupBySymbol(hits, limit)
	for i := range out {
		// Case-folded candidate guesses can fill the page, but cannot
		// displace an exact spelling from a different repository.
		if !q.fold || slices.ContainsFunc(q.names, out[i].MatchesName) {
			out[i].origin = explicitMatch
		}
	}
	return out, nil
}

func (e *Engine) declarationMatches(ctx context.Context, worktree string, q nameLookup) ([]SearchResult, error) {
	exact, terms := q.terms()
	var conditions []string
	args := []any{worktree}
	if names, params := q.nameCondition(terms); names != "" {
		conditions = append(conditions, names)
		args = append(args, params...)
	}
	files := q.files
	if len(files) > 0 {
		// Keep every OR arm on indexed node columns. Mixing a file column
		// into this OR forces a scan on large name-plus-path requests.
		conditions = append(conditions, "n.file_id IN (SELECT id FROM files WHERE worktree=? AND path IN ("+strings.Repeat("?,", len(files)-1)+"?))")
		args = append(args, worktree)
		for _, path := range files {
			args = append(args, path)
		}
	}
	if len(conditions) == 0 {
		return nil, nil
	}
	// ValueTier comes from the path in Go. A SQL limit could discard product
	// matches for tests that sort earlier by path.
	stmt := `
SELECT n.id, n.name, n.qualified_name, n.kind, f.language, f.path, n.start_line, f.content_hash, n.is_test, n.signature
  FROM nodes n JOIN files f ON f.id = n.file_id
 WHERE f.worktree = ? AND (` + strings.Join(conditions, " OR ") + `)`
	if q.kind != "" {
		stmt += " AND n.kind = ?"
		args = append(args, q.kind)
	}
	if q.lang != "" {
		stmt += " AND f.language = ?"
		args = append(args, q.lang)
	}
	rows, err := e.st.DB.QueryContext(ctx, stmt+" ORDER BY f.path, "+nodeOrderSQL, args...)
	if err != nil {
		return nil, err
	}
	// A read-only query: rows.Err below reports any read failure, and Close only
	// releases the statement.
	defer func() { _ = rows.Close() }()
	var out []SearchResult
	for rows.Next() {
		var r SearchResult
		if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind,
			&r.Language, &r.Path, &r.Line, &r.fileHash, &r.isTest, &r.Signature); err != nil {
			return nil, err
		}
		if q.suffixes {
			check := r
			if q.fold {
				check.Name = strings.ToLower(check.Name)
				check.QualifiedName = strings.ToLower(check.QualifiedName)
			}
			r.Score = taskMatchScore(check, exact, files)
			if r.Score == 0 {
				continue
			}
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.SortStableFunc(out, func(a, b SearchResult) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), ValueTier(a)-ValueTier(b))
	})
	return out, nil
}

// A named method in an explicit file should beat file-only matches, even
// when the method occurs well past the first page of the file's outline.
func taskMatchScore(r SearchResult, names map[string]bool, files []string) float64 {
	score := 0.0
	if slices.Contains(files, r.Path) {
		score++
	}
	if names[r.Name] || names[r.QualifiedName] {
		return score + 2
	}
	for name := range names {
		if r.MatchesName(name) {
			// Prefer a complete spelling to a receiver suffix, while
			// keeping a match in the requested file ahead of both.
			return score + 1.5
		}
	}
	return score
}
