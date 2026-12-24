package graph

import (
	"context"
	"database/sql"
	"slices"
	"sort"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// Resolve links references to declarations in the same worktree and
// language family. Calls keep a ranked set of edge_candidates for traces.
// Each edge also stores its best target for single-target readers. A full
// rebuild publishes both representations in one transaction.
func (e *Engine) Resolve(ctx context.Context, worktree string, prog Progress) error {
	// Base sub-phase label. Every resolve sub-phase (below, inside the tx) starts
	// with this prefix, so a matcher keyed on "resolving references" still fires and
	// a cancel-on-resolve observer aborts before any DB work opens.
	prog.Phase("resolving references")
	// WriteTxBulk (128 MiB page cache, foreign keys OFF for the transaction) is safe
	// here by the WriteTxBulk contract: this tx only inserts (edge_id, dst_node_id)
	// candidate rows it just SELECTed from edges/nodes in the same tx, deletes
	// edge_candidates rows (an FK child referenced by nothing) and updates
	// edges.dst_node_id (referenced by nothing). It deletes no parent row that a
	// CASCADE/SET NULL would otherwise clean up, so disabling FK enforcement for the
	// duration cannot orphan anything. A post-resolve `PRAGMA foreign_key_check`
	// (see resolve_test.go) guards this invariant.
	return e.st.WriteTxBulk(ctx, func(c store.Conn) error {
		// A single-worktree store (the common `recarto index` case) owns every
		// edge_candidate and call edge, so the clear below can use a table-wide
		// truncate instead of probing edge_candidates once per call edge — the
		// per-edge filtered delete cost ~25s on graphql-platform's re-resolve.
		var hasOthers int
		if err := c.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM files WHERE worktree <> ?)`, worktree).Scan(&hasOthers); err != nil {
			return err
		}
		singleWorktree := hasOthers == 0

		// idx_edge_candidates_dst (dst_node_id) exists for cascade-on-node-delete and
		// the candidate/trace readers, but NO resolve query uses it: the strategies
		// dedup via the PRIMARY KEY (edge_id, dst_node_id), and S5's NOT EXISTS, the
		// denormalize, and the clear all key on edge_id. Maintaining it across the
		// ~900k candidate inserts (and the clear's deletes) is pure overhead, so drop
		// it for the duration and rebuild it once at the end. The DROP/CREATE live in
		// this write tx, so WAL readers keep the committed index until COMMIT then see
		// the rebuilt one; a rolled-back attempt restores it. Incremental resolve
		// touches few rows and leaves the index in place.
		if _, err := c.ExecContext(ctx, `DROP INDEX IF EXISTS idx_edge_candidates_dst`); err != nil {
			return err
		}

		// Strategies read candidates and non-call links, never the previous
		// call target. Keep that target until applyWinners can compare it.
		if err := clearCallCandidates(ctx, c, worktree, singleWorktree); err != nil {
			return err
		}

		// Inheritance and interface dispatch depend on the resolved base types.
		if err := resolveNonCallEdges(ctx, c, worktree); err != nil {
			return err
		}

		// Record each winner as its candidates arrive. A separate pass
		// over every candidate is expensive on large graphs.
		m, err := buildResolveMaps(ctx, c, worktree)
		if err != nil {
			return err
		}
		// Typed, inherited and interface lookup share the same receiver scopes.
		if err := buildReceiverTypes(ctx, c, worktree, m); err != nil {
			return err
		}

		// Priority matters: an earlier match for the same (call, target)
		// keeps its confidence. Local functions shadow class methods.
		// SQL strategies use RETURNING and the Go lookups fold their own
		// candidates, so no additional read of edge_candidates is needed.
		if err := resolveLocalAndSelf(ctx, c, m); err != nil {
			return err
		}
		prog.Phase("resolving references (1/8: module calls)")
		if err := markModuleBindings(ctx, c, worktree, m); err != nil {
			return err
		}
		if err := foldStrategy(ctx, c, m, allImportedCalls+returningCandidates, worktree); err != nil {
			return err
		}
		if err := foldStrategy(ctx, c, m, allReexportedCalls+returningCandidates, worktree); err != nil {
			return err
		}
		prog.Phase("resolving references (2/8: typed receivers)")
		if err := foldStrategy(ctx, c, m, stratTypedReceiver+returningCandidates, worktree); err != nil {
			return err
		}
		if err := foldStrategy(ctx, c, m, stratGoPromoted+returningCandidates, worktree); err != nil {
			return err
		}
		if err := foldStrategy(ctx, c, m, stratInherited+returningCandidates, worktree); err != nil {
			return err
		}
		prog.Phase("resolving references (3/8: static + interface)")
		if err := resolveStatic(ctx, c, m); err != nil {
			return err
		}
		if err := foldStrategy(ctx, c, m, stratInterface+returningCandidates, worktree); err != nil {
			return err
		}
		prog.Phase("resolving references (4/8: name fallback)")
		if err := resolveNameFallback(ctx, c, m); err != nil {
			return err
		}
		prog.Phase("resolving references (5/8: constructors)")
		if err := resolveImplicitConstructors(ctx, c, m); err != nil {
			return err
		}

		prog.Phase("resolving references (6/8: picking best targets)")
		if err := applyWinners(ctx, c, m.calls); err != nil {
			return err
		}
		if err := resolveDependentCalls(ctx, c, worktree, true); err != nil {
			return err
		}
		// Rebuild the dst_node_id index dropped above, in one bulk pass over the final
		// candidate set rather than incrementally across every insert.
		prog.Phase("resolving references (7/8: rebuilding index)")
		if _, err := c.ExecContext(ctx,
			`CREATE INDEX IF NOT EXISTS idx_edge_candidates_dst ON edge_candidates(dst_node_id)`); err != nil {
			return err
		}
		// Refresh planner statistics over the rewritten graph. The store never ran
		// ANALYZE before, so every query was costed from guesses — which is one bad
		// estimate away from a table scan (the read paths that matter are CROSS
		// JOIN-pinned, but ad-hoc shapes like query_graph filters are not).
		// analysis_limit bounds the per-index scan so this stays sub-second even on
		// a multi-hundred-MB store (SQLite's recommended production setting).
		// Incremental resolve skips this: stats from the last full pass stay valid.
		prog.Phase("resolving references (8/8: analyzing)")
		if _, err := c.ExecContext(ctx, `PRAGMA analysis_limit=1000`); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `ANALYZE`); err != nil {
			return err
		}
		// Drop the shared prefix temp table so it does not linger on this pooled
		// connection after the transaction commits.
		_, err = c.ExecContext(ctx, dropReceiverTypes)
		return err
	})
}

func clearCallCandidates(ctx context.Context, c store.Conn, worktree string, singleWorktree bool) error {
	if singleWorktree {
		_, err := c.ExecContext(ctx, `DELETE FROM edge_candidates`)
		return err
	}
	_, err := c.ExecContext(ctx, `
DELETE FROM edge_candidates WHERE edge_id IN (
  SELECT e.id FROM edges e JOIN files f ON f.id = e.file_id
   WHERE f.worktree = ? AND e.kind = 'calls')`, worktree)
	return err
}

const dropReceiverTypes = `DROP TABLE IF EXISTS recv_types; DROP TABLE IF EXISTS python_mro;`
const receiverTypes = `CREATE TEMP TABLE python_mro(
  root_id TEXT, node_id TEXT, position INTEGER, PRIMARY KEY(root_id,node_id)) WITHOUT ROWID;
CREATE TEMP TABLE recv_types (
  edge_id     TEXT,
  dst_name    TEXT,
  ef_language TEXT,
  syntax      TEXT,
  type_name   TEXT,
  file_id     TEXT,
  local_class INTEGER,
  rooted INTEGER,
  rust_method TEXT,
  python_class TEXT,
  arg_count INTEGER);`

// buildReceiverTypes materializes the distinct types of each receiver
// at its call offset. The innermost half-open scope wins. Equal scopes
// can contribute multiple trait bounds. Top-level calls work even without
// a containing declaration. Reading each (file, name) bucket once avoids
// repeated SQLite interval scans on large files.
func buildReceiverTypes(ctx context.Context, c store.Conn, worktree string, m *resolveMaps) error {
	if _, err := c.ExecContext(ctx, dropReceiverTypes+receiverTypes); err != nil {
		return err
	}

	// Load the remaining worktree slice of the graph into memory. The single write
	// connection cannot hold an open cursor while inserting, so every result set
	// is fully drained and closed before the next query or the insert loop runs.
	// File languages and call positions come from the shared resolve maps.

	// (file_id, receiver name) -> bindings in the worktree.
	type receiverType struct {
		typeName string
		rooted   bool
	}
	type binding struct {
		receiverType
		start, end int64
	}
	bindings := map[fileName][]binding{}
	if err := scan(ctx, c, `
SELECT tb.file_id, tb.name, tb.type_name, tb.scope_start_byte, tb.scope_end_byte, tb.rooted
  FROM type_bindings tb JOIN files f ON f.id = tb.file_id
 WHERE f.worktree = ?`,
		func(rows *sql.Rows) error {
			var k fileName
			var b binding
			if err := rows.Scan(&k.file, &k.name, &b.typeName, &b.start, &b.end, &b.rooted); err != nil {
				return err
			}
			bindings[k] = append(bindings[k], b)
			return nil
		}, worktree); err != nil {
		return err
	}

	stmt, err := c.PrepareContext(ctx,
		`INSERT INTO recv_types(edge_id, dst_name, ef_language, syntax, type_name, file_id, local_class, rooted, arg_count) VALUES (?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }() // a statement close frees memory only; the transaction reports write errors

	var pythonReceivers bool
	seen := map[receiverType]struct{}{} // DISTINCT type per edge; reused across edges
	for _, e := range m.calls {
		if e.dstRecv == "" || e.syntax == "new" || e.syntax == "result" || e.rooted {
			continue
		}
		bs := bindings[fileName{e.fileID, e.dstRecv}]
		if len(bs) == 0 {
			continue
		}
		// The innermost declaration shadows outer ones. Keep equally
		// scoped alternatives, e.g. multiple bounds on a Rust parameter.
		lo, hi := int64(-1), int64(0)
		for _, b := range bs {
			if b.start <= e.start && e.start < b.end &&
				(b.start > lo || b.start == lo && b.end < hi) {
				lo, hi = b.start, b.end
			}
		}
		if lo < 0 {
			continue
		}
		lang := m.files[e.fileID].lang
		pythonReceivers = pythonReceivers || lang == "python"
		clear(seen)
		for _, b := range bs {
			if b.start == lo && b.end == hi {
				if _, dup := seen[b.receiverType]; dup {
					continue
				}
				seen[b.receiverType] = struct{}{}
				if b.typeName != "dynamic" {
					e.bound = true
				}
				local := lang == "python" && m.pyClasses[fileName{e.fileID, b.typeName[strings.LastIndex(b.typeName, ".")+1:]}]
				if _, err := stmt.ExecContext(ctx, e.id, e.dstName, lang, e.syntax, b.typeName, e.fileID, local, b.rooted, e.argCount); err != nil {
					return err
				}
			}
		}
	}
	if _, err := c.ExecContext(ctx, rustSelfMethods); err != nil {
		return err
	}
	if pythonReceivers {
		if err := bindPythonTypes(ctx, c, worktree); err != nil {
			return err
		}
		if err := scan(ctx, c, `SELECT rt.edge_id,`+noPythonParent+` FROM recv_types rt WHERE rt.python_class IS NOT NULL`, func(r *sql.Rows) error {
			var id string
			var noParent bool
			if err := r.Scan(&id, &noParent); err != nil {
				return err
			}
			m.edges[id].imported = true
			m.edges[id].noGuess = noParent
			return nil
		}); err != nil {
			return err
		}
	}
	if len(m.pyClasses) != 0 {
		if err := pythonMethodOrder(ctx, c, worktree); err != nil {
			return err
		}
	}
	return bindDerivedReceivers(ctx, c, worktree, m)
}

// scan runs query and invokes fn for each row, draining and closing the cursor
// before returning — the pattern the single write connection requires (it cannot
// hold an open Rows while a later query or insert runs on the same connection).
func scan(ctx context.Context, c store.Conn, query string, fn func(*sql.Rows) error, args ...any) error {
	return store.ReadRows(ctx, c, query, func(rows *sql.Rows) error {
		for rows.Next() {
			if err := fn(rows); err != nil {
				return err
			}
		}
		return nil
	}, args...)
}

// resolveNameFallback is the Go form of stratNameFallback (S5): for every call
// edge that no higher-confidence strategy matched, bind it to same-name callables
// in the language family, filtered by call form (see fallbackKey.matches),
// capped at 10 per edge in locality order, with a confidence that reflects
// ambiguity (a unique match is 0.45, several are 0.2).
//
// The full resolver ranks in memory to avoid a whole-worktree window
// sort. S1-S4 have already set the winners for the calls they resolved.
func resolveNameFallback(ctx context.Context, c store.Conn, m *resolveMaps) error {
	files := m.files
	stmt, err := c.PrepareContext(ctx,
		`INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method) VALUES (?,?,?,'name')`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }() // a statement close frees memory only; the transaction reports write errors

	// Count only targets that this call can reach. Filtering once per
	// distinct spelling and call form bounds work for common method names.
	eligible := make(map[fallbackKey][]*resolveNode)
	var cand []denormWinner
	for _, e := range m.calls {
		// Explicit base calls can bind only through the class hierarchy.
		if e.winner != nil || e.dstName == "" || e.noGuess || e.imported && e.dstRecv == "" || e.dstRecv == "super()" || e.rooted && e.syntax != "new" ||
			(e.dstRecv == "base" && files[e.fileID].lang == "csharp") {
			continue
		}
		ef := files[e.fileID]
		key := fallbackKey{argCount: e.argCount, lang: ef.lang, name: e.dstName, bare: e.dstRecv == "", syntax: e.syntax, bound: e.bound}
		if ef.lang == "csharp" && e.syntax == "new" {
			key.qualifier, key.rooted = e.dstRecv, e.rooted
			if m.localConstruction(e) {
				key.localFile = e.fileID
			}
		}
		if ef.lang == "csharp" && m.privateNames[e.dstName] {
			key.caller = e.source
		}
		matches, seen := eligible[key]
		if !seen {
			matches = key.targets(m)
			eligible[key] = matches
		}
		if len(matches) == 0 {
			continue
		}
		// Confidence depends on ambiguity before the cap. Use the same
		// locality order for capped matches and for the final winner.
		conf := 0.2
		if len(matches) == 1 {
			conf = 0.45
		}
		cand = cand[:0]
		for _, match := range matches {
			cand = append(cand, m.candidate(e, match.id, conf))
		}
		sort.Slice(cand, func(a, b int) bool {
			return betterCandidate(cand[a], cand[b])
		})
		winner := cand[0] // the slice is reused for the next edge
		e.winner = &winner
		n := min(len(cand), 10)
		for _, r := range cand[:n] {
			if _, err := stmt.ExecContext(ctx, e.id, r.dstID, conf); err != nil {
				return err
			}
		}
	}
	return nil
}

// returningCandidates is appended to each SQL candidate strategy so its
// INSERT OR IGNORE streams back the rows it actually inserted — exactly the rows
// that survive in the candidate table — for the winner fold.
const returningCandidates = "\nRETURNING edge_id, dst_node_id, confidence"

// foldStrategy runs an `INSERT OR IGNORE ... RETURNING edge_id, dst_node_id,
// confidence` candidate strategy and folds every inserted row into winners via
// foldCandidate. Draining the RETURNING cursor is what makes SQLite perform the
// insert, so scan (which drains fully) both writes the candidates and collects
// the winners in one pass.
func foldStrategy(ctx context.Context, c store.Conn, m *resolveMaps,
	strat string, args ...any) error {
	return scan(ctx, c, strat, func(rows *sql.Rows) error {
		var edgeID, dstID string
		var conf float64
		if err := rows.Scan(&edgeID, &dstID, &conf); err != nil {
			return err
		}
		foldCandidate(m, edgeID, dstID, conf)
		return nil
	}, args...)
}

// The worktree filter on every strategy guarantees a known call and target.
func foldCandidate(m *resolveMaps, edgeID, dstID string, conf float64) {
	e := m.edges[edgeID]
	cand := m.candidate(e, dstID, conf)
	if e.winner == nil || betterCandidate(cand, *e.winner) {
		e.winner = &cand
	}
}

func (m *resolveMaps) candidate(e *callSite, dstID string, conf float64) denormWinner {
	n := m.nodes[dstID]
	path := m.files[n.fileID].path
	return denormWinner{
		dstID:    dstID,
		conf:     conf,
		sameFile: n.fileID == e.fileID,
		sameDir:  topDir(path) == topDir(m.files[e.fileID].path),
		path:     path,
		start:    n.start,
	}
}

// resolveImplicitConstructors is the full-index counterpart of stratImplicitCtor.
// The previous passes already know which calls have no candidate. Use those
// calls and the type declarations in memory instead of scanning edges again.
func resolveImplicitConstructors(ctx context.Context, c store.Conn, m *resolveMaps) error {
	stmt, err := c.PrepareContext(ctx,
		`INSERT INTO edge_candidates(edge_id, dst_node_id, confidence, method) VALUES (?,?,0.45,'ctor')`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, e := range m.calls {
		if e.winner != nil || e.noGuess || e.imported && e.dstRecv == "" || len(m.types[e.dstName]) == 0 || e.dstName == "" {
			continue
		}
		lang := m.files[e.fileID].lang
		if e.syntax == "member" || e.syntax == "type_hint" || e.syntax != "new" && slices.Contains(explicitConstruction, lang) {
			continue
		}
		for _, n := range m.types[e.dstName] {
			if n.dispatch == "explicit_ctor" || !n.accepts(e.argCount) {
				continue
			}
			if lang == "csharp" && !matchesQualified(n.qn, e.dstRecv, e.dstName, e.rooted) {
				continue
			}
			if !sameLangFamily(lang, m.files[n.fileID].lang) {
				continue
			}
			if _, err := stmt.ExecContext(ctx, e.id, n.id); err != nil {
				return err
			}
			foldCandidate(m, e.id, n.id, 0.45)
		}
	}
	return nil
}

// denormWinner is a call edge's best candidate so far, with the locality keys
// precomputed relative to that edge for the denormalize ordering.
type denormWinner struct {
	dstID             string
	conf              float64
	sameFile, sameDir bool
	path              string
	start             int64
}

// betterCandidate reports whether a outranks b under the denormalize order:
// higher confidence, then same-file, then same-top-dir, then path / start_byte /
// id ascending — the stable total order the SQL ORDER BY ... LIMIT 1 applied so a
// re-index of unchanged code picks the same winner every time.
func betterCandidate(a, b denormWinner) bool {
	if a.conf != b.conf {
		return a.conf > b.conf
	}
	if a.sameFile != b.sameFile {
		return a.sameFile
	}
	if a.sameDir != b.sameDir {
		return a.sameDir
	}
	if a.path != b.path {
		return a.path < b.path
	}
	if a.start != b.start {
		return a.start < b.start
	}
	return a.dstID < b.dstID
}

// topDir returns the leading path segment up to and including the first '/', or
// "" for a root-level path — matching the SQL substr(path,1,instr(path,'/')) used
// for the "same top-level directory" locality tiebreak (two root-level files both
// yield "" and so compare equal, the intended same-directory semantics).
func topDir(p string) string {
	if i := strings.IndexByte(p, '/'); i >= 0 {
		return p[:i+1]
	}
	return ""
}

// deleteFile removes a file's graph rows for the given worktree. nodes/edges
// cascade via FK; nodes_fts rows are dropped manually (FTS5 is unlinked).
// Its removed rows count at ts.at (see insertDeltas).
func (e *Engine) deleteFile(ctx context.Context, worktree, path string, ts stamp) error {
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		// A vanished file's symbols journal as removed (same identity rules as
		// writeFileGraph; the file's id row still exists at this point).
		{
			rows, err := c.QueryContext(ctx, `
SELECT n.qualified_name, n.kind FROM nodes n JOIN files f ON f.id = n.file_id
 WHERE f.worktree = ? AND f.path = ?`, worktree, path)
			if err != nil {
				return err
			}
			var removed []deltaRow
			for rows.Next() {
				var qn, kind string
				if err := rows.Scan(&qn, &kind); err != nil {
					rows.Close()
					return err
				}
				removed = append(removed, deltaRow{qn: qn, kind: kind, change: "removed"})
			}
			rows.Close()
			if err := rows.Err(); err != nil {
				return err
			}
			if err := insertDeltas(ctx, c, worktree, path, removed, ts); err != nil {
				return err
			}
		}
		if _, err := c.ExecContext(ctx, `
DELETE FROM nodes_fts WHERE rowid IN (
  SELECT r.fts_rowid FROM node_fts_rows r
  JOIN nodes n ON n.id = r.node_id JOIN files f ON f.id = n.file_id
  WHERE f.worktree = ? AND f.path = ?)`, worktree, path); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `
DELETE FROM nodes_fts_stem WHERE rowid IN (
  SELECT r.fts_rowid FROM node_fts_rows r
  JOIN nodes n ON n.id = r.node_id JOIN files f ON f.id = n.file_id
  WHERE f.worktree = ? AND f.path = ?)`, worktree, path); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `
DELETE FROM nodes_fts_tri WHERE rowid IN (
  SELECT r.fts_rowid FROM node_fts_rows r
  JOIN nodes n ON n.id = r.node_id JOIN files f ON f.id = n.file_id
  WHERE f.worktree = ? AND f.path = ?)`, worktree, path); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx,
			`DELETE FROM files WHERE worktree = ? AND path = ?`, worktree, path)
		return err
	})
}
