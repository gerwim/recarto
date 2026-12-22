package graph

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

// SnippetResult is the structured result of Snippet. A miss is Found=false (not
// an error); only genuine faults (stale byte range, vanished file) return an error.
type SnippetResult struct {
	Found         bool
	Truncated     bool
	Path          string // repo-relative file of the returned definition ("" on a miss)
	StartLine     int
	EndLine       int
	QualifiedName string
	Snippet       string
	Usage         SnippetUsage `json:"-"`
}

// SnippetCandidate identifies one definition. The ref also distinguishes
// overloads that share a name, file and starting line.
type SnippetCandidate struct {
	Path          string
	StartLine     int
	Kind          string
	QualifiedName string
	Ref           string

	startByte, endByte, endLine  int
	id, fileHash, name, language string
	isTest                       bool
}

const maxSnippetCandidates = 25

// Nodes can keep their IDs across edits. Bind the ID to the indexed file
// version, and check the full file hash again before using any byte offsets.
func symbolRef(id, hash string) string {
	if id == "" || len(hash) < 16 {
		return ""
	}
	return "ref:" + id + "@" + hash[:16]
}

// For a reference, route by ID even if the file changed. The actual lookup
// can then explain why the caller needs to refresh the reference.
func snippetMatch(path, symbol string) (string, []any) {
	cond, args := literalSymbol(symbol)
	if rest, ok := strings.CutPrefix(symbol, "ref:"); ok {
		id, _, _ := strings.Cut(rest, "@")
		cond, args = "n.id = ?", []any{id}
	}
	if path != "" {
		cond += " AND f.path = ?"
		args = append(args, path)
	}
	return cond, args
}

// SnippetByName resolves a name or versioned reference across the worktree.
func (e *Engine) SnippetByName(ctx context.Context, worktree, symbol string) (SnippetResult, []SnippetCandidate, error) {
	return e.LookupSnippet(ctx, worktree, "", symbol)
}

// LookupSnippet reads and accounts for one complete CLI or engine result.
func (e *Engine) LookupSnippet(ctx context.Context, worktree, path, symbol string) (SnippetResult, []SnippetCandidate, error) {
	res, candidates, err := e.ReadSnippet(ctx, worktree, path, symbol)
	if err == nil && res.Found {
		RecordSnippets(ctx, res.Usage)
	}
	return res, candidates, err
}

// ReadSnippet keeps byte ranges from one database snapshot. Callers that
// paginate or batch should record only the snippets they actually deliver.
func (e *Engine) ReadSnippet(ctx context.Context, worktree, path, symbol string) (SnippetResult, []SnippetCandidate, error) {
	cands, truncated, err := definitions(ctx, e.st.DB, worktree, path, symbol)
	if err != nil || len(cands) == 0 || truncated || (len(cands) > 1 && !isOverloadSet(cands)) {
		return SnippetResult{Truncated: truncated}, cands, err
	}
	res, err := e.readDefinitions(ctx, worktree, cands)
	return res, nil, err
}

// definitions is shared by snippets and impact analysis. A truncated set can
// only be returned for disambiguation, never used as a complete root set.
func definitions(ctx context.Context, db store.Conn, worktree, path, symbol string) ([]SnippetCandidate, bool, error) {
	cands, more, err := definitionRows(ctx, db, worktree, path, symbol, maxSnippetCandidates)
	if err != nil || more {
		// A partial list cannot establish that all matches belong to one type.
		return cands, more, err
	}
	return collapseOwnedConstructors(cands), false, nil
}

// definitionRows shares reference validation and exact-over-suffix precedence
// across snippets, impact analysis and call traces. Traces can aggregate a
// wider set of root definitions and retain individual constructors.
func definitionRows(ctx context.Context, db store.Conn, worktree, path, symbol string, limit int) ([]SnippetCandidate, bool, error) {
	symbol = canonicalSymbol(symbol)
	cond, args := snippetMatch(path, symbol)
	args = append([]any{symbol, worktree}, args...)
	var cands []SnippetCandidate
	err := store.ReadRows(ctx, db, `
SELECT f.path, n.start_line, n.kind, n.qualified_name, n.start_byte, n.end_byte,
       n.end_line, f.content_hash, n.id, n.name, f.language, n.is_test, (n.qualified_name = ?) AS exact
  FROM nodes n JOIN files f ON f.id = n.file_id
 WHERE f.worktree = ? AND `+cond+`
 ORDER BY exact DESC, f.path, `+nodeOrderSQL+` LIMIT ?`, func(rows *sql.Rows) error {
		var qualified bool
		for rows.Next() {
			var c SnippetCandidate
			var exact bool
			if err := rows.Scan(&c.Path, &c.StartLine, &c.Kind, &c.QualifiedName, &c.startByte,
				&c.endByte, &c.endLine, &c.fileHash, &c.id, &c.name, &c.language, &c.isTest, &exact); err != nil {
				return err
			}
			if qualified && !exact {
				break
			}
			qualified = exact
			c.Ref = symbolRef(c.id, c.fileHash)
			cands = append(cands, c)
		}
		return nil
	}, append(args, limit+1)...)
	if err != nil || len(cands) == 0 {
		return nil, false, err
	}
	if strings.HasPrefix(symbol, "ref:") && cands[0].Ref != symbol {
		return nil, false, errors.New("graph: stale symbol reference, search again for the current definition")
	}
	return cands[:min(len(cands), limit)], len(cands) > limit, nil
}

// HasSymbol reports whether worktree's graph holds a symbol the read tools
// resolve symbol to, within file path when path is not "".
func (e *Engine) HasSymbol(ctx context.Context, worktree, path, symbol string) (bool, error) {
	cond, args := snippetMatch(path, canonicalSymbol(symbol))
	args = append([]any{worktree}, args...)
	query := `SELECT 1 FROM nodes n JOIN files f ON f.id = n.file_id WHERE f.worktree = ? AND ` + cond
	var one int
	err := e.st.DB.QueryRowContext(ctx, query+" LIMIT 1", args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// literalSymbol returns the condition on nodes n that n is symbol as written,
// and its arguments: n's bare name, its qualified name, or, when symbol has a
// dot, the end of its qualified name after a dot (Type.Method). Names compare
// byte for byte, including case, underscores and percent signs.
func literalSymbol(symbol string) (cond string, args []any) {
	cond, args = declarationSymbol(symbol)
	if lastDot(symbol) < 0 {
		return cond, args
	}
	// Declarations with a dot in the name itself, notably C# namespaces,
	// live in the smaller idx_nodes_dotted index.
	suffix := "." + symbol
	return "(" + cond + ` OR n.rowid IN (SELECT rowid FROM nodes WHERE instr(name,'.') > 0
		AND substr(qualified_name, -length(?)) = ?))`, append(args, suffix, suffix)
}

// Graph construction appends the declared name to its qualifier. Seek by
// the last path segment before checking a suffix. This covers type edges
// without scanning every dotted namespace on each hierarchy lookup.
func declarationSymbol(symbol string) (cond string, args []any) {
	if dot := lastDot(symbol); dot >= 0 {
		suffix := "." + symbol
		return `(n.name = ? OR n.qualified_name = ?
			OR (n.name = ? AND substr(n.qualified_name, -length(?)) = ?))`,
			[]any{symbol, symbol, symbol[dot+1:], suffix, suffix}
	}
	return `(n.name = ? OR n.qualified_name = ?)`, []any{symbol, symbol}
}

// IndexedSymbols reports whether an index of worktree has finished once
// (built) and, when it has, whether the index as it stands holds a symbol
// spelled exactly as each of symbols, case included: its bare name, its
// qualified name, or the Type.Method end of its qualified name (literalSymbol).
// A refresh rewrites the index file by file, so while one runs, or after one
// was cut short, each file counts in the version last indexed. has is nil when
// built is false.
func (e *Engine) IndexedSymbols(ctx context.Context, worktree string, nonGit bool, symbols []string) (built bool, has []bool, err error) {
	err = e.st.ReadTx(ctx, func(q store.Conn) error {
		s, err := readIndexState(ctx, q, worktree)
		if err != nil {
			return err
		}
		done, err := codeMapDone(ctx, q, worktree, nonGit, s)
		if err != nil {
			return err
		}
		built = mapStatus(s, done).Built
		if !built {
			return nil
		}
		has = make([]bool, len(symbols))
		for i, symbol := range symbols {
			cond, args := literalSymbol(canonicalSymbol(symbol))
			args = append([]any{worktree}, args...)
			var one int
			err := q.QueryRowContext(ctx, `SELECT 1 FROM nodes n JOIN files f ON f.id = n.file_id WHERE f.worktree = ? AND `+cond+` LIMIT 1`, args...).Scan(&one)
			if err == nil {
				has[i] = true
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		return nil
	})
	return built, has, err
}

// isOverloadSet reports whether every candidate is the same logical symbol — one
// qualified name in one file: a method overload set. That is exactly the case the
// candidate list cannot disambiguate (same qualified name AND same file), so it is
// safe to merge. Same-name symbols in *different* files keep their file as a
// disambiguator and stay ambiguous; a bare/empty qualified name is never merged.
func isOverloadSet(cands []SnippetCandidate) bool {
	if len(cands) < 2 {
		return false
	}
	qn, path := cands[0].QualifiedName, cands[0].Path
	if qn == "" || !strings.Contains(qn, ".") {
		return false // a bare name is not a reliable identity; treat as ambiguous
	}
	for _, c := range cands[1:] {
		if c.QualifiedName != qn || c.Path != path {
			return false
		}
	}
	return true
}

// maxOverloadBodies caps how many overload bodies are inlined into one combined
// snippet; beyond this the remaining locations are listed so a pathological
// overload set cannot blow the token budget.
const maxOverloadBodies = 10

// readDefinitions reads the file once for a single definition or a set of
// overloads. A file edited since indexing may still fit the old byte ranges.
func (e *Engine) readDefinitions(ctx context.Context, worktree string, cands []SnippetCandidate) (SnippetResult, error) {
	first := cands[0]
	content, err := readSourceFile(worktree, first.Path)
	if err != nil {
		return SnippetResult{}, err
	}
	if sha256hex(content) != first.fileHash {
		return SnippetResult{}, fmt.Errorf("graph: %s changed since indexing (reindex needed)", first.Path)
	}
	res := SnippetResult{Found: true, Path: first.Path, QualifiedName: first.QualifiedName, StartLine: first.StartLine}
	var b strings.Builder
	if len(cands) > 1 {
		fmt.Fprintf(&b, "// %s — %d overloads\n", first.QualifiedName, len(cands))
	}
	for i, c := range cands {
		if i >= maxOverloadBodies {
			res.Truncated = true
			fmt.Fprintf(&b, "// … also at %s:%d (%s)\n", c.Path, c.StartLine, c.Ref)
			continue
		}
		if c.startByte < 0 || c.endByte > len(content) || c.startByte > c.endByte {
			return SnippetResult{}, fmt.Errorf("graph: stale byte range at %s:%d (reindex needed)", c.Path, c.StartLine)
		}
		res.EndLine = max(res.EndLine, c.endLine)
		body := content[c.startByte:c.endByte]
		if len(cands) == 1 {
			res.Snippet = string(body)
		} else {
			if i > 0 {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "// %s:%d\n%s\n", c.Path, c.StartLine, body)
		}
	}
	if len(cands) > 1 {
		res.Snippet = b.String()
	}
	res.Usage = SnippetUsage{
		ledger: e.led, path: first.Path, file: ledger.EstimateTokensBytes(len(content)),
		body: ledger.EstimateTokens(res.Snippet),
	}
	return res, nil
}

// SnippetUsage holds only the sizes needed for the savings estimate.
type SnippetUsage struct {
	ledger     *ledger.Ledger
	path       string
	file, body int
}

// RecordSnippets compares a batch against one file read per distinct file,
// even when several requested definitions live in it. Count the complete
// body once on the first page so continuations cannot inflate the estimate.
func RecordSnippets(ctx context.Context, delivered ...SnippetUsage) {
	type source struct {
		ledger *ledger.Ledger
		path   string
	}
	savings := make(map[source]int)
	for _, u := range delivered {
		if u.ledger == nil {
			continue
		}
		key := source{u.ledger, u.path}
		if _, ok := savings[key]; !ok {
			savings[key] = u.file
		}
		savings[key] -= u.body
	}
	// One transaction per store, regardless of the number of files.
	totals := make(map[*ledger.Ledger]map[string]int64)
	for key, saved := range savings {
		if totals[key.ledger] == nil {
			totals[key.ledger] = make(map[string]int64)
		}
		counts := totals[key.ledger]
		counts["graph_queries"]++
		if saved > 0 {
			counts["graph_tokens_saved"] += int64(saved)
		}
	}
	for l, counts := range totals {
		_ = l.IncrBatch(ctx, "lifetime", counts)
	}
}

// collapseOwnedConstructors drops a constructor candidate when one of the other
// candidates is the very type that declares it — i.e. the constructor's qualified
// name is "<typeQN>.<ctorName>" and a type-like candidate has qualified name
// "<typeQN>". In C#/Java a type and its constructor share the bare name, so a
// file-less lookup for the type matched both and bounced the caller with a
// spurious "ambiguous" prompt; the constructor's source is a subset of the type's
// and is not a genuine alternative. Real ambiguity — two distinct same-named
// types — is untouched, since neither type owns the other's constructor. A Rust
// impl block shares its type's qualified name the same way and folds into the
// type likewise (its methods stay reachable as Type.method).
func collapseOwnedConstructors(cands []SnippetCandidate) []SnippetCandidate {
	typeQNs := make(map[string]bool, len(cands))
	for _, c := range cands {
		if typeLikeKinds[c.Kind] {
			typeQNs[c.QualifiedName] = true
		}
	}
	if len(typeQNs) == 0 {
		return cands
	}
	out := cands[:0:0]
	for _, c := range cands {
		if !ownedByType(c.Kind, c.QualifiedName, typeQNs) {
			out = append(out, c)
		}
	}
	return out
}

func ownedByType(kind, qualified string, types map[string]bool) bool {
	switch kind {
	case "impl":
		return types[qualified]
	case "constructor":
		i := lastDot(qualified)
		return i >= 0 && types[qualified[:i]]
	}
	return false
}

// typeLikeKinds are declaration kinds that own a constructor sharing their name.
var typeLikeKinds = map[string]bool{
	"class": true, "struct": true, "record": true,
	"interface": true, "enum": true, "type": true,
}

// canonicalSymbol rewrites a symbol to the stored qualified-name form: every
// indexed language's qualified name is dot-separated, but Rust writes paths with
// "::", so "Body::let_go" (an impl method) is looked up as "Body.let_go" and
// "geo::Square" as "geo.Square". No stored name contains "::", so this never
// changes what a dotted or bare input matches.
func canonicalSymbol(s string) string { return strings.ReplaceAll(s, "::", ".") }

// lastDot returns the index of the final '.' in s, or -1 if there is none.
func lastDot(s string) int {
	for i := len(s) - 1; i >= 0; i-- {
		if s[i] == '.' {
			return i
		}
	}
	return -1
}

// Snippet is the file-scoped convenience form for callers expecting one match.
func (e *Engine) Snippet(ctx context.Context, worktree, path, symbol string) (SnippetResult, error) {
	res, _, err := e.LookupSnippet(ctx, worktree, path, symbol)
	return res, err
}
