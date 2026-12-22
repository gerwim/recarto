package graph

import (
	"context"
	"math"
	"strings"
)

// Reference is one place a symbol is used: a graph edge targeting it (kind
// calls|imports|extends|implements|annotates|references) or, for what the graph
// cannot see (comments, config, dynamically-bound sites, unparsed files), a
// word-boundary text match (kind "text"). Edge references carry the enclosing
// source symbol; text references carry the matching line.
type Reference struct {
	Path   string
	Line   int
	Kind   string
	From   string // qualified name of the referencing symbol, "" at file scope
	Text   string // matching line (text refs only)
	IsTest bool
	Match  string // resolved, name (unresolved edge), or text
}

// ReferencesMeta reports whether the symbol matched any graph node (Resolved)
// and whether the combined list was capped (Truncated).
type ReferencesMeta struct {
	Resolved  bool
	Truncated bool
}

// ReferenceName is the form find_references and find_implementations look a symbol up by.
func ReferenceName(symbol string) string { return canonicalSymbol(strings.TrimSpace(symbol)) }

// References returns resolved uses, then unresolved name matches, then a
// word-boundary text sweep deduplicated against the graph by path and line.
// A dotted symbol matches a qualified-name suffix. The sweep uses the leaf
// name and excludes known declarations and other resolved targets in
// unchanged files. The default limit of 50 covers all three sources.
//
// NOTE: bare-name queries on common method names (Get, Close, String) can
// match unrelated same-named call sites among unresolved edges — pass a
// Type.Method form to narrow.
func (e *Engine) References(ctx context.Context, worktree, symbol string, limit int) ([]Reference, ReferencesMeta, error) {
	var meta ReferencesMeta
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, math.MaxInt-1) // probe one row beyond the page
	symbol = ReferenceName(symbol)
	if symbol == "" || strings.HasSuffix(symbol, ".") {
		return nil, meta, nil
	}
	leaf := symbol
	var recv string // non-empty only when input is dotted
	if i := lastDot(symbol); i >= 0 {
		leaf = symbol[i+1:]
		// receiver is the segment immediately before the leaf
		prefix := symbol[:i]
		if j := lastDot(prefix); j >= 0 {
			recv = prefix[j+1:]
		} else {
			recv = prefix
		}
	}
	cond, args := literalSymbol(symbol)
	targets := `SELECT n.id FROM nodes n JOIN files f ON f.id = n.file_id
                   WHERE f.worktree = ? AND ` + cond
	args = append([]any{worktree}, args...)
	if err := e.st.DB.QueryRowContext(ctx, "SELECT EXISTS("+targets+")", args...).Scan(&meta.Resolved); err != nil {
		return nil, meta, err
	}

	// Keep both arms indexable. A candidate already resolved to another
	// target is not evidence for this one, even if its spelling matches.
	const edgeSelect = `
SELECT f.path AS path, e2.line AS line, e2.kind AS kind, COALESCE(sn.qualified_name,'') AS fromq,
       CASE WHEN e2.dst_node_id IS NULL THEN 'name' ELSE 'resolved' END AS matched, coalesce(sn.is_test,0)
  FROM edges e2
  JOIN files f ON f.id = e2.file_id
  LEFT JOIN nodes sn ON sn.id = e2.src_node_id
 WHERE f.worktree = ? AND e2.kind <> 'contains' AND `
	query := "WITH targets AS (" + targets + ") " + edgeSelect + `e2.dst_node_id IN (SELECT id FROM targets)
UNION` + edgeSelect + `e2.dst_node_id IS NULL AND e2.dst_name = ?`
	args = append(args, worktree, worktree, leaf)
	if recv != "" {
		query += " AND e2.dst_recv = ?"
		args = append(args, recv)
	}
	// Resolved edges precede name-only matches even on a short page.
	query += " ORDER BY matched DESC, path, line, kind, fromq LIMIT ?"
	args = append(args, limit+1)
	rows, err := e.st.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, meta, err
	}
	var refs []Reference
	seen := make(map[referenceSite]bool)
	for rows.Next() {
		var r Reference
		if err := rows.Scan(&r.Path, &r.Line, &r.Kind, &r.From, &r.Match, &r.IsTest); err != nil {
			_ = rows.Close()
			return nil, meta, err
		}
		if r.From == "" {
			r.IsTest = isTestPath(r.Path)
		}
		refs = append(refs, r)
		seen[referenceSite{r.Path, r.Line}] = true
	}
	_ = rows.Close()
	if err := rows.Err(); err != nil {
		return nil, meta, err
	}

	if len(refs) > limit {
		// Edge query returned more than limit: cap and skip sweep.
		refs = refs[:limit]
		meta.Truncated = true
	} else {
		// Always run the text sweep — even when edge hits == limit — so that
		// unseen text refs are discovered and Truncated is set honestly.
		refs, meta.Truncated, err = e.textSweep(ctx, worktree, symbol, limit, refs, seen, false)
		if err != nil {
			return nil, meta, err
		}
	}
	_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
	return refs, meta, nil
}

type referenceSite struct {
	path string
	line int
}

func (e *Engine) textSweep(ctx context.Context, worktree, symbol string, limit int, refs []Reference, seen map[referenceSite]bool, noSymbols bool) ([]Reference, bool, error) {
	leaf := symbol[lastDot(symbol)+1:]
	if leaf == "" {
		return refs, false, nil
	}
	matcher := lineMatcher{required: []byte(leaf), word: true}
	if !noSymbols {
		exclude, err := e.referenceExclusions(ctx, worktree, symbol, leaf)
		if err != nil {
			return nil, false, err
		}
		matcher.exclude = exclude
	}
	// The sweep yields one hit per line. At most len(refs) can be
	// duplicates, so one extra hit beyond the full page is sufficient.
	matches, meta, err := e.searchContent(ctx, worktree, matcher, ContentSearchOpts{
		Limit: limit + 1, MaxPerFile: limit + 1, NoSymbols: noSymbols,
	})
	if err != nil {
		return nil, false, err
	}
	truncated := meta.Truncated || meta.Unreadable > 0
	for _, m := range matches {
		key := referenceSite{m.Path, m.Line}
		if seen[key] {
			continue
		}
		if len(refs) >= limit {
			truncated = true
			break
		}
		refs = append(refs, Reference{
			Path: m.Path, Line: m.Line, Kind: "text", Match: "text", From: m.Symbol, Text: m.Text, IsTest: m.isTest || isTestPath(m.Path),
		})
	}
	return refs, truncated, nil
}

// TextReferences is References' word-boundary text sweep alone: every hit is
// kind "text". noSymbols leaves hits without their enclosing symbol, for a
// worktree whose graph is set aside. Resolved is false. Truncated is set when
// more hits than limit exist, even if all hits are in a single file.
func (e *Engine) TextReferences(ctx context.Context, worktree, symbol string, limit int, noSymbols bool) ([]Reference, ReferencesMeta, error) {
	if limit <= 0 {
		limit = DefaultListLimit
	}
	limit = min(limit, math.MaxInt-1) // probe one row beyond the page
	symbol = ReferenceName(symbol)
	if symbol == "" {
		return []Reference{}, ReferencesMeta{}, nil
	}
	refs, truncated, err := e.textSweep(ctx, worktree, symbol, limit, nil, nil, noSymbols)
	if err != nil {
		return nil, ReferencesMeta{}, err
	}
	_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
	return refs, ReferencesMeta{Truncated: truncated}, nil
}
