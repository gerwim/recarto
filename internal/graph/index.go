package graph

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// IndexFile parses src and atomically (re)writes the file's nodes/edges and its
// files row. Unsupported extensions are skipped (no error). It runs in one short
// WriteTx so a file's graph is replaced atomically and the lock is held briefly.
func (e *Engine) IndexFile(ctx context.Context, worktree, path string, src []byte, mtime, size int64) error {
	return e.indexEntry(ctx, worktree, FileEntry{Path: path, Mtime: mtime, Size: size}, src)
}

func (e *Engine) indexEntry(ctx context.Context, worktree string, fe FileEntry, src []byte) error {
	path := fe.Path
	lang, ok := parse.LangForExt(path)
	if !ok {
		return nil
	}
	res, err := e.reg.ParseFile(lang, path, src)
	if err != nil {
		return err
	}
	g, err := buildFileGraph(path, src, res)
	if err != nil {
		return err
	}
	hash := sha256hex(src)
	anchorHash := anchorHashFor(src, hash)
	t := e.clk.Now()
	now := t.UnixMilli()
	edits, err := e.pendingEdits(worktree)
	if err != nil {
		return err
	}
	// The hook's own edit is the latest its version includes, so its change
	// keeps the hook's time; the edits left to another index that this version
	// includes are part of it.
	done, _ := creditOf(edits[path], hash, t.UnixNano(), t.UnixNano(), listedVersion{}, now)
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		st, err := prepareWriteStmts(ctx, c, g.internalIDs())
		if err != nil {
			return err
		}
		defer st.Close()
		pf := parsedFile{path: path, lang: res.Language, graph: g, hash: hash, anchorHash: anchorHash, mtime: fe.Mtime, size: fe.Size, stat: fe.stat}
		ts := stamp{at: now, seen: now, now: now}
		return st.writeFiles(ctx, c, worktree, []parsedFile{pf}, []stamp{ts})
	}); err != nil {
		return err
	}
	return e.removeEdits(worktree, done)
}

// ReindexFileIncremental rewrites one file's graph and re-resolves only what
// that edit can affect, with the same guards Reconcile applies: the names whose
// nodes in the file changed scope the affected edge set, and a change to its
// `extends` edges re-scopes the methods of the class that carries it, since
// interface dispatch in OTHER files reads them (structureChanged). Only a
// Python base change resolves fully. This is the post-edit hook path — a full
// Resolve per keystroke cost ~14s on a large repo for a one-file change.
// While another process indexes the worktree, the method leaves the edit, with
// the time it counts at, to that process.
func (e *Engine) ReindexFileIncremental(ctx context.Context, worktree, path string, src []byte, mtime, size int64) error {
	return e.reindexEntry(ctx, worktree, FileEntry{Path: path, Mtime: mtime, Size: size}, src)
}

func (e *Engine) reindexEntry(ctx context.Context, worktree string, fe FileEntry, src []byte) error {
	release, ok, err := store.TryLockFile(e.indexLockPath(worktree))
	if err != nil {
		return err
	}
	if ok {
		err = e.reindexFile(ctx, worktree, fe, src)
		release()
	} else {
		// Another process indexes the worktree. The hook must not wait, and
		// writing beside it could let its older parse of this file overwrite
		// the edit: leave the edit to that process. Its record comes before
		// the mark, so the pass the mark starts sees it. A record that fails
		// still leaves the mark: the edit is indexed, as a version no record names.
		err = errors.Join(e.recordEdit(worktree, fe.Path, src, fe.Mtime, fe.Size, e.clk.Now().UnixNano()), e.markDeferred(worktree))
	}
	return errors.Join(err, e.takeDeferred(ctx, worktree))
}

// reindexFile is ReindexFileIncremental's work under worktree's index lock.
func (e *Engine) reindexFile(ctx context.Context, worktree string, fe FileEntry, src []byte) error {
	path := fe.Path
	if _, ok := parse.LangForExt(path); !ok {
		return nil
	}
	before, err := e.captureDirty(ctx, worktree, []string{path})
	if err != nil {
		return err
	}
	// A hook makes two commits: file contents, then resolution. A failed
	// second commit must be recoverable even if the git token did not move.
	// Only clear our own marker. An older one may cover unrelated files.
	marked, err := e.resolvePending(ctx, worktree)
	if err != nil {
		return err
	}
	if err := e.markBeforeWrites(ctx, worktree, true, marked); err != nil {
		return err
	}
	if err := e.indexEntry(ctx, worktree, fe, src); err != nil {
		return err
	}
	if err := e.resolveChanges(ctx, worktree, before, noopProgress{}); err != nil {
		return err
	}
	if marked {
		return nil
	}
	return e.clearResolvePending(ctx, worktree)
}

// writeStmts holds the per-row INSERT statements of the file-graph write path,
// prepared once per transaction so a batch of files reuses them (compiling each
// statement once instead of once per row — a large saving with the pure-Go
// SQLite driver). All statements are bound to the transaction's connection.
//
// Per-row prepared statements are the measured optimum here: a 200-row
// multi-VALUES variant made the writer ~40% SLOWER on modernc (big bind arrays
// + VALUES coroutine, with no per-call round trip to amortize in an embedded
// driver) — don't reintroduce it.
type writeStmts struct {
	id             int64
	semantic       semanticWriter
	node           *sql.Stmt
	nodeUpd        *sql.Stmt
	formUpd        *sql.Stmt
	source         *sql.Stmt
	ftsRow         *sql.Stmt
	fts            *sql.Stmt
	ftsStem        *sql.Stmt
	ftsTri         *sql.Stmt
	edge           *sql.Stmt
	argumentTypes  *sql.Stmt
	argument       *sql.Stmt
	result         *sql.Stmt
	member         *sql.Stmt
	moduleType     *sql.Stmt
	moduleBase     *sql.Stmt
	modulePath     *sql.Stmt
	moduleCall     *sql.Stmt
	moduleExport   *sql.Stmt
	moduleReexport *sql.Stmt
	packageName    *sql.Stmt
	binding        *sql.Stmt
	contains       *sql.Stmt
}

// Files, references and bindings have no identity outside this database.
// Reserve one ID per row, including a possible new file. A file update
// may leave a gap. Symbol references still use independent UUIDs.
func (g fileGraph) internalIDs() int64 {
	return 1 + int64(len(g.edges)) + int64(len(g.contains)) + int64(len(g.bindings))
}

func (s *writeStmts) nextID() string {
	s.id++
	return strconv.FormatInt(s.id, 10)
}

// prepareWriteStmts compiles the hot insert statements on c. The caller must
// Close the result before the transaction commits.
func prepareWriteStmts(ctx context.Context, c store.Conn, count int64) (*writeStmts, error) {
	var s writeStmts
	// Reserve the batch inside the same transaction as the rows. A retry
	// rolls back both. Decimal IDs and existing UUIDs are disjoint.
	if err := c.QueryRowContext(ctx, `
	INSERT INTO meta(key,value) VALUES ('graph_next_id',?)
	ON CONFLICT(key) DO UPDATE SET value = value + excluded.value
	RETURNING value - ?`, count, count).Scan(&s.id); err != nil {
		return nil, err
	}
	var err error
	prep := func(q string) *sql.Stmt {
		if err != nil {
			return nil
		}
		var st *sql.Stmt
		st, err = c.PrepareContext(ctx, q)
		return st
	}
	s.node = prep(`INSERT INTO nodes(id,file_id,kind,name,qualified_name,parent_name,signature,
		   start_byte,end_byte,start_line,end_line,body_hash,dispatch,local_start_byte,local_end_byte,is_test,
		   min_args,param_count,variadic,parameters,is_private,result_type,awaited_type,body_form)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	s.nodeUpd = prep(`UPDATE nodes SET parent_name=?,signature=?,start_byte=?,end_byte=?,start_line=?,end_line=?,
		   body_hash=?,dispatch=?,local_start_byte=?,local_end_byte=?,is_test=?,
		   min_args=?,param_count=?,variadic=?,parameters=?,is_private=?,result_type=?,awaited_type=?,body_form=?
		 WHERE id=?`)
	s.formUpd = prep(`UPDATE nodes SET body_form=? WHERE id=?`)
	s.source = prep(`INSERT INTO source_fts(tags) VALUES (?)`)
	if searchMode() == contextualSimilarity {
		s.semantic.stmt = prep(storeDocuments)
	}
	s.ftsRow = prep(`INSERT INTO node_fts_rows(node_id) VALUES (?)`)
	// OR REPLACE: a mapping rowid may land on an orphaned FTS row (its node deleted
	// before node_fts_rows existed); overwrite it instead of failing.
	s.fts = prep(`INSERT OR REPLACE INTO nodes_fts(rowid,node_id,name,qualified_name) VALUES (?,?,?,?)`)
	s.ftsStem = prep(`INSERT OR REPLACE INTO nodes_fts_stem(
		rowid,node_id,name,qualified_name,declaration,location,documentation)
		VALUES (?,?,?,?,?,?,?)`)
	s.ftsTri = prep(`INSERT OR REPLACE INTO nodes_fts_tri(rowid,node_id,content) VALUES (?,?,?)`)
	s.edge = prep(`INSERT INTO edges(id,src_node_id,dst_name,dst_recv,kind,file_id,line,syntax,start_byte,rooted,arg_count)
		 VALUES (?,?,?,?,?,?,?,?,?,?,?)`)
	s.packageName = prep(`INSERT OR IGNORE INTO module_members(file_id,name) VALUES (?,?)`)
	s.moduleType = prep(`INSERT OR REPLACE INTO module_types(file_id,local_name,specifier,name) VALUES (?,?,?,?)`)
	s.moduleBase = prep(`INSERT OR REPLACE INTO module_bases(edge_id,specifier,namespace) VALUES (?,?,?)`)
	s.modulePath = prep(`INSERT OR IGNORE INTO module_paths(file_id,specifier) VALUES (?,?)`)
	s.moduleReexport = prep(`INSERT OR REPLACE INTO module_reexports(file_id,name,specifier,target) VALUES (?,?,?,?)`)
	s.moduleExport = prep(`INSERT OR REPLACE INTO module_exports(file_id,name,node_id,uncertain) VALUES (?,?,?,?)`)
	s.moduleCall = prep(`INSERT OR REPLACE INTO module_calls(edge_id,specifier,name,package_key) VALUES (?,?,?,?)`)
	s.member = prep(`INSERT INTO member_receivers(edge_id,receiver,member) VALUES (?,?,?)`)
	s.result = prep(`INSERT INTO call_results(edge_id,producer_id,awaited,result_index,result_count) VALUES (?,?,?,?,?)`)
	s.argumentTypes = prep(`INSERT INTO java_arguments(edge_id,types) VALUES (?,?)`)
	s.argument = prep(`INSERT INTO call_arguments(edge_id,parent_id,position,name,elements) VALUES (?,?,?,?,?)`)
	s.binding = prep(`INSERT INTO type_bindings(id,file_id,name,type_name,scope_start_byte,scope_end_byte,rooted,member_owner)
		 VALUES (?,?,?,?,?,?,?,?)`)
	s.contains = prep(`INSERT INTO edges(id,src_node_id,dst_node_id,dst_name,kind,file_id,line)
		 VALUES (?,?,?,?,?,?,?)`)
	if err != nil {
		s.Close()
		return nil, err
	}
	return &s, nil
}

// Close releases the prepared statements (safe on a partially-prepared set).
func (s *writeStmts) Close() {
	for _, st := range []*sql.Stmt{
		s.node, s.nodeUpd, s.formUpd, s.source, s.semantic.stmt, s.ftsRow, s.fts, s.ftsStem, s.ftsTri,
		s.edge, s.argumentTypes, s.argument, s.result, s.member, s.binding, s.contains, s.moduleType, s.moduleBase, s.modulePath, s.moduleCall, s.moduleExport, s.moduleReexport, s.packageName,
	} {
		if st != nil {
			_ = st.Close()
		}
	}
}

// lineStart returns the byte offset of the start of the line containing pos.
func lineStart(src []byte, pos uint) uint {
	if int(pos) > len(src) {
		pos = uint(len(src))
	}
	if i := bytes.LastIndexByte(src[:pos], '\n'); i >= 0 {
		return uint(i + 1)
	}
	return 0
}

// signatureOf returns the symbol's first source line (trimmed, capped), used as a
// cheap one-line signature surfaced in search results.
func signatureOf(src []byte, start uint, max int) string {
	if int(start) >= len(src) {
		return ""
	}
	line := src[start:]
	if i := bytes.IndexByte(line, '\n'); i >= 0 {
		line = line[:i]
	}
	s := strings.TrimSpace(string(line))
	if len(s) > max {
		// Cap is by bytes; dropping an incomplete trailing rune (a multibyte rune
		// split at the boundary) keeps the result valid UTF-8.
		s = strings.ToValidUTF8(s[:max], "")
	}
	return s
}

// fileGraph holds the rows built by a parse worker, including qualified
// names, search terms and containment. The writer reserves local IDs and
// splits the file path once. It never needs the source or syntax tree.
type fileGraph struct {
	module    moduleRows
	source    string
	results   []resultRow
	argTypes  []argTypesRow
	arguments []argumentRow
	nodes     []nodeRow
	edges     []edgeRow
	bindings  []bindingRow
	contains  []containsRow
}

type nodeRow struct {
	form                                      parse.BodyForm
	resultType, awaitedType                   string
	isTest, private                           bool
	id, kind, name, qn, parentName, signature string
	startByte, endByte, startLine, endLine    int64
	bodyHash                                  string
	declaration, documentation                string
	ftsName, ftsQN, ftsTri                    string
	dispatch, parameters                      string
	localStart, localEnd                      int64
	callParameters
}

type edgeRow struct {
	member              *parse.MemberAccess
	src                 any // node id, or nil for a file-scope reference
	dstName, recv, kind string
	syntax              string
	line, startByte     int64
	argCount            int
	rooted              bool
}

type argTypesRow struct {
	edge  int
	types string
}

type argumentRow struct {
	edge, parent       int
	position, elements int
	name               string
}

type bindingRow struct {
	memberOwner          string
	name, typeName       string
	scopeStart, scopeEnd int64
	rooted               bool
}

type containsRow struct {
	parentID, childID string
	line              int64
}

// buildFileGraph computes the rows for one file in a parse worker. Only the
// serial writer needs a database connection. Preserve capture order so it
// can match declarations against existing rows on an incremental update.
func buildFileGraph(path string, src []byte, res parse.Result) (fileGraph, error) {
	spans := indexSpans(res.Symbols)
	testFile := isTestPath(path)
	g := fileGraph{
		module:   indexModule(path, res),
		source:   sourceTags(path, src),
		nodes:    make([]nodeRow, len(res.Symbols)),
		edges:    make([]edgeRow, 0, len(res.Edges)+len(res.Arguments)),
		bindings: make([]bindingRow, 0, len(res.Bindings)),
		contains: make([]containsRow, 0, len(res.Symbols)),
	}

	// Visit parents before children, retaining the original query order in
	// g.nodes. A block namespace only governs its own children. A file-scoped
	// namespace (C# namespace N;) also governs subsequent top-level symbols.
	var namespace string
	for _, i := range spans.order {
		s := res.Symbols[i]
		prefix := namespace
		if p := spans.parent[i]; p >= 0 {
			prefix = g.nodes[p].qn
		} else if s.FileScoped {
			namespace, prefix = s.Name, ""
		}
		qn := s.Name
		if s.RecvType != "" {
			qn = s.RecvType + "." + qn
		}
		if prefix != "" {
			qn = prefix + "." + qn
		}
		// Store identifier-split components alongside the raw name so a query for
		// a single component word ("Renderer") matches a PascalCase symbol
		// ("MessageRenderer"); the default unicode61 tokenizer cannot split
		// camelCase on its own. The dotted qualified name also feeds the FTS so a
		// namespace/class word ("Domain") surfaces its members.
		// Primary exact index (unicode61) + the porter-stemmed broadener share the
		// same identifier-split content; the trigram broadener stores the raw name +
		// qualified name for substring matching.
		ftsName, ftsQN := ftsText(s.Name), ftsText(qn)
		// The reported line and one-line signature anchor on the line declaring
		// the symbol's NAME, not the span start: a C# attribute (or TS decorator)
		// is part of the declaration node, so the span starts at the attribute and
		// would misreport both the line and the signature ("[Obsolete(...)]"
		// instead of the method header). The byte span stays attribute-inclusive —
		// snippets should show the attribute.
		declLine, sigFrom := s.StartLine, s.StartByte
		if s.NameLine > 0 {
			declLine = s.NameLine
			sigFrom = lineStart(src, s.NameByte)
		}
		signature := signatureOf(src, sigFrom, 200)
		g.nodes[i] = nodeRow{
			resultType: resultTypeName(s.ResultType), awaitedType: resultTypeName(s.AwaitedType),
			private: s.Private, isTest: testFile || s.Kind == "test" || res.Language == "rust" && rustTestMember(qn),
			id: ids.NewNode(), kind: s.Kind, name: s.Name, qn: qn, parentName: parentSegment(qn),
			signature:     signature,
			declaration:   declarationTerms(signature),
			documentation: docTerms(src, &s, res.Language),
			startByte:     int64(s.StartByte), endByte: int64(s.EndByte),
			startLine: int64(declLine), endLine: int64(s.EndLine),
			form: s.BodyForm, bodyHash: s.BodyHash, dispatch: s.Dispatch,
			callParameters: callParameters{paramCount: -1}, localStart: int64(s.LocalStart), localEnd: int64(s.LocalEnd),
			ftsName: ftsName, ftsQN: ftsQN, ftsTri: s.Name + " " + qn,
		}
		if s.Parameters != nil {
			if len(s.Parameters.Items) > 0 {
				data, err := json.Marshal(s.Parameters.Items)
				if err != nil {
					return fileGraph{}, err
				}
				g.nodes[i].parameters = string(data)
			}
			g.nodes[i].callParameters = callParameters{minArgs: s.Parameters.Required, paramCount: s.Parameters.Count(), variadic: s.Parameters.Variadic}
		}
	}
	for i, p := range spans.parent {
		if p >= 0 {
			g.contains = append(g.contains, containsRow{
				parentID: g.nodes[p].id, childID: g.nodes[i].id, line: int64(res.Symbols[i].StartLine),
			})
		}
	}

	for i, ed := range res.Edges {
		if types := res.ArgumentTypes[i]; len(types) > 0 {
			raw, err := json.Marshal(types)
			if err != nil {
				return fileGraph{}, err
			}
			g.argTypes = append(g.argTypes, argTypesRow{i, string(raw)})
		}
		var owner any
		if i := spans.enclosing(ed.StartByte); i >= 0 {
			owner = g.nodes[i].id
			if ed.Kind == "annotates" && ed.Syntax != "derive" && testAnnotation(res.Language, ed.DstName) {
				g.nodes[i].isTest = true
			}
		}
		g.edges = append(g.edges, edgeRow{
			member: ed.Member, src: owner, dstName: ed.DstName, recv: ed.Recv, kind: ed.Kind,
			line: int64(ed.Line), syntax: ed.Syntax, startByte: int64(ed.StartByte), rooted: ed.Rooted, argCount: ed.ArgCount,
		})
	}

	// Propagate a fixture or test method's classification to its
	// children after all attributes have been assigned to their owners.
	if !testFile {
		for _, i := range spans.order {
			if parent := spans.parent[i]; parent >= 0 && g.nodes[parent].isTest {
				g.nodes[i].isTest = true
			}
		}
	}

	// Prefer the lexical scope when available. Other bindings belong to
	// their enclosing declaration or, at the top level, to the file.
	for _, b := range res.Bindings {
		var owner string
		start, end := int64(0), int64(len(src))
		if b.ScopeEnd > b.StartByte {
			start, end = int64(b.StartByte), int64(b.ScopeEnd)
		} else if i := spans.enclosing(b.StartByte); i >= 0 {
			start, end = g.nodes[i].startByte, g.nodes[i].endByte
			if b.Member {
				owner = g.nodes[i].qn
			}
		}
		g.bindings = append(g.bindings, bindingRow{
			memberOwner: owner, name: b.Name, typeName: b.TypeName, scopeStart: start, scopeEnd: end, rooted: b.Rooted,
		})
	}
	if len(res.Arguments) > 0 || len(res.Results) > 0 {
		g.addCallDependencies(res)
	}
	return g, nil
}

// End offsets identify a call independently of whether it is nested.
// Only named calls can provide a return type or an argument signature.
func (g *fileGraph) addCallDependencies(res parse.Result) {
	calls := make(map[uint]int)
	for i, edge := range res.Edges {
		if edge.CallEnd != 0 && edge.DstName != "" {
			calls[edge.CallEnd] = i
		}
	}
	if len(res.Results) > 0 {
		g.addResults(res, calls)
	}
	for _, use := range res.Arguments {
		parent, ok := calls[use.ParentEnd]
		if !ok {
			continue
		}
		child := use.Creation
		g.arguments = append(g.arguments, argumentRow{
			edge: len(g.edges), parent: parent, position: use.Position, elements: use.Elements, name: use.Name,
		})
		g.edges = append(g.edges, edgeRow{
			src: g.edges[parent].src, kind: child.Kind, syntax: child.Syntax, line: int64(child.Line),
			startByte: int64(child.StartByte), argCount: child.ArgCount,
		})
	}
}

// fileWrite tracks the state of one file only for the current transaction.
// A retry must reacquire all row IDs and recalculate which nodes will survive.
type fileWrite struct {
	file         *parsedFile
	ts           stamp
	sourceID     int64
	fileID       string
	refreshTerms bool
	kept         map[string]int64
}

// writeFiles groups writes by table in a single transaction. File triggers
// take SQLite statement savepoints, which flush pending FTS5 data. Inserting
// a file between each pair of graphs would force thousands of small flushes.
// Module upserts do the same, so write relations after all declarations.
func (st *writeStmts) writeFiles(ctx context.Context, c store.Conn, worktree string, batch []parsedFile, stamps []stamp) error {
	writes := make([]fileWrite, 0, len(batch))
	for i := range batch {
		pf := &batch[i]
		if pf.write != replaceGraph {
			if err := st.refreshFile(ctx, c, worktree, *pf); err != nil {
				return err
			}
			continue
		}
		id, err := st.writeSource(ctx, pf.graph.source)
		if err != nil {
			return err
		}
		writes = append(writes, fileWrite{file: pf, ts: stamps[i], sourceID: id})
	}
	for i := range writes {
		if err := st.upsertFile(ctx, c, worktree, &writes[i]); err != nil {
			return err
		}
	}
	for i := range writes {
		if err := st.writeDeclarations(ctx, worktree, &writes[i]); err != nil {
			return err
		}
	}
	for i := range writes {
		w := &writes[i]
		if err := st.writeRelations(ctx, w.fileID, w.file.graph); err != nil {
			return err
		}
	}
	return nil
}

// Capture journal deltas and surviving node IDs before replacing old rows.
func (st *writeStmts) upsertFile(ctx context.Context, c store.Conn, worktree string, w *fileWrite) error {
	pf, ts := w.file, w.ts
	path, lang, g := pf.path, pf.lang, pf.graph
	var kept map[string]int64
	// Upsert the files row and obtain its id.
	var fileID string
	var refreshTerms, parserUpgrade bool
	err := c.QueryRowContext(ctx,
		`SELECT id, refresh_terms<>0, reparse AND content_hash=? FROM files WHERE worktree=? AND path=?`, pf.hash, worktree, path).Scan(&fileID, &refreshTerms, &parserUpgrade)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		fileID = st.nextID()
		if _, err := c.ExecContext(ctx,
			`INSERT INTO files(id,worktree,path,language,content_hash,anchor_hash,mtime,size,inode,ctime_ns,last_indexed_at,source_rowid,go_package)
			 VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			fileID, worktree, path, lang, pf.hash, pf.anchorHash, pf.mtime, pf.size, pf.stat.inode, pf.stat.ctime, ts.now, w.sourceID, g.module.goPackage); err != nil {
			return err
		}
		// A first index normally journals nothing (fresh-clone flood guard), but
		// a path with earlier journal rows is a delete-then-recreate (branch
		// switch, stash pop): journal its symbols as added so the prior
		// "removed" folds to a present disposition instead of standing as false.
		if err := journalRecreatedFileDeltas(ctx, c, worktree, path, g.nodes, ts); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		// Journal symbol-level deltas before the old rows are replaced — this is
		// the only moment both node sets exist. Genuinely new files journal
		// nothing (see the ErrNoRows recreate carve-out above).
		// An unchanged source parsed with a newer grammar is not an edit.
		if !parserUpgrade {
			if err := journalFileDeltas(ctx, c, worktree, path, fileID, g.nodes, ts); err != nil {
				return err
			}
		}
		// Keep the ids of nodes whose identity survived the edit, so edges and
		// candidates elsewhere that point at them stay valid (no ON DELETE SET
		// NULL / CASCADE) and incremental resolve can skip them (see nameSeqs).
		if kept, err = reuseNodeIDs(ctx, c, fileID, g); err != nil {
			return err
		}
		keepIDs := make([]string, 0, len(kept)) // never nil: JSON null would make NOT IN match nothing
		for id := range kept {
			keepIDs = append(keepIDs, id)
		}
		keepJSON, err := json.Marshal(keepIDs)
		if err != nil {
			return err
		}
		// Drop the replaced nodes' FTS rows before deleting them (FTS5 is not
		// linked); kept nodes retain their row IDs.
		for _, q := range []string{
			`DELETE FROM nodes_fts WHERE rowid IN (SELECT fts_rowid FROM node_fts_rows WHERE node_id IN (` + staleNodes + `))`,
			`DELETE FROM nodes_fts_stem WHERE rowid IN (SELECT fts_rowid FROM node_fts_rows WHERE node_id IN (` + staleNodes + `))`,
			`DELETE FROM nodes_fts_tri WHERE rowid IN (SELECT fts_rowid FROM node_fts_rows WHERE node_id IN (` + staleNodes + `))`,
			`DELETE FROM nodes WHERE id IN (` + staleNodes + `)`,
		} {
			if _, err := c.ExecContext(ctx, q, fileID, string(keepJSON)); err != nil {
				return err
			}
		}
		// Surviving node IDs may lose or change their exported names.
		if len(g.module.paths) > 0 || lang == "python" || lang == "go" {
			if _, err := c.ExecContext(ctx, `DELETE FROM module_members WHERE file_id=?`, fileID); err != nil {
				return err
			}
		}
		if lang == "python" {
			if _, err := c.ExecContext(ctx, `DELETE FROM module_types WHERE file_id=?`, fileID); err != nil {
				return err
			}
		}
		// Go package keys depend on declarations, not just the file path.
		if lang == "go" {
			if _, err := c.ExecContext(ctx, `DELETE FROM module_paths WHERE file_id=?`, fileID); err != nil {
				return err
			}
		}
		if len(g.module.paths) > 0 && moduleFamily(lang) == scriptModules {
			if _, err := c.ExecContext(ctx, `DELETE FROM module_reexports WHERE file_id=?`, fileID); err != nil {
				return err
			}
		}
		if lang == "go" || len(g.module.paths) > 0 {
			if _, err := c.ExecContext(ctx, `DELETE FROM module_exports WHERE file_id=?`, fileID); err != nil {
				return err
			}
		}
		for _, q := range []string{
			`DELETE FROM edges WHERE file_id=?`,
			`DELETE FROM type_bindings WHERE file_id=?`,
		} {
			if _, err := c.ExecContext(ctx, q, fileID); err != nil {
				return err
			}
		}
		if _, err := c.ExecContext(ctx,
			`UPDATE files SET refresh_terms=0,reparse=0,language=?,content_hash=?,anchor_hash=?,mtime=?,size=?,inode=?,ctime_ns=?,last_indexed_at=?,source_rowid=?,go_package=? WHERE id=?`,
			lang, pf.hash, pf.anchorHash, pf.mtime, pf.size, pf.stat.inode, pf.stat.ctime, ts.now, w.sourceID, g.module.goPackage, fileID); err != nil {
			return err
		}
	}

	w.fileID, w.refreshTerms, w.kept = fileID, refreshTerms, kept
	return nil
}

// A node whose identity and ordinal survived the edit keeps its id and
// gets its position and signature refreshed. Only the rest are replaced.
func (st *writeStmts) writeDeclarations(ctx context.Context, worktree string, w *fileWrite) error {
	g, path, fileID := w.file.graph, w.file.path, w.fileID
	location := locationTerms(path)
	documents := semanticFile{path: path}
	encode := st.semantic.stmt != nil && !isGeneratedPath(path)
	for i := range g.nodes {
		n := &g.nodes[i]
		rowID, exists := w.kept[n.id]
		if exists {
			if _, err := st.nodeUpd.ExecContext(ctx, n.parentName, n.signature,
				n.startByte, n.endByte, n.startLine, n.endLine,
				n.bodyHash, n.dispatch, n.localStart, n.localEnd, n.isTest,
				n.minArgs, n.paramCount, n.variadic, n.parameters, n.private, n.resultType, n.awaitedType, n.form, n.id); err != nil {
				return err
			}
		} else {
			var err error
			rowID, err = st.insertNode(ctx, fileID, n)
			if err != nil {
				return err
			}
		}
		// Comments and parameter names can change even when a declaration
		// retains its identity and its body hash.
		if err := st.writeDocument(ctx, rowID, n, location, exists && w.refreshTerms); err != nil {
			return err
		}
		if encode {
			st.semantic.add(&documents, rowID, n, location)
		}
	}
	if st.semantic.stmt != nil {
		if err := st.semantic.write(ctx, worktree, documents); err != nil {
			return err
		}
	}
	return nil
}

func (st *writeStmts) writeBindings(ctx context.Context, fileID string, g fileGraph) error {
	for i := range g.bindings {
		b := &g.bindings[i]
		if _, err := st.binding.ExecContext(ctx,
			st.nextID(), fileID, b.name, b.typeName, b.scopeStart, b.scopeEnd, b.rooted, b.memberOwner); err != nil {
			return err
		}
	}
	return nil
}

func (st *writeStmts) writeRelations(ctx context.Context, fileID string, g fileGraph) error {
	if err := st.writeBindings(ctx, fileID, g); err != nil {
		return err
	}
	if err := st.writeEdges(ctx, fileID, g); err != nil {
		return err
	}
	for i := range g.contains {
		cn := &g.contains[i]
		if _, err := st.contains.ExecContext(ctx,
			st.nextID(), cn.parentID, cn.childID, "", "contains", fileID, cn.line); err != nil {
			return err
		}
	}
	return nil
}

func (s *writeStmts) writeEdges(ctx context.Context, fileID string, g fileGraph) error {
	// Reserve this file's edges together. Argument links refer to their
	// positions, so no per-file table of string IDs has to stay live.
	first := s.id + 1
	s.id += int64(len(g.edges))
	edgeID := func(i int) string { return strconv.FormatInt(first+int64(i), 10) }
	for i := range g.edges {
		ed := &g.edges[i]
		if _, err := s.edge.ExecContext(ctx, edgeID(i), ed.src, ed.dstName, ed.recv, ed.kind, fileID,
			ed.line, ed.syntax, ed.startByte, ed.rooted, ed.argCount); err != nil {
			return err
		}
		if ed.member != nil {
			if _, err := s.member.ExecContext(ctx, edgeID(i), ed.member.Receiver, ed.member.Name); err != nil {
				return err
			}
		}
	}
	for _, a := range g.argTypes {
		if _, err := s.argumentTypes.ExecContext(ctx, edgeID(a.edge), a.types); err != nil {
			return err
		}
	}
	if err := s.writeModule(ctx, fileID, g, edgeID); err != nil {
		return err
	}
	if err := s.writeModuleBases(ctx, g, edgeID); err != nil {
		return err
	}
	for _, r := range g.results {
		if _, err := s.result.ExecContext(ctx, edgeID(r.edge), edgeID(r.producer), r.awaited, r.index, r.count); err != nil {
			return err
		}
	}
	for _, a := range g.arguments {
		if _, err := s.argument.ExecContext(ctx, edgeID(a.edge), edgeID(a.parent), a.position, a.name, a.elements); err != nil {
			return err
		}
	}
	return nil
}

// insertNode writes the declaration and the two name-only search indexes.
// Its row ID is shared with the independently refreshed stemmed document.
func (s *writeStmts) insertNode(ctx context.Context, fileID string, n *nodeRow) (int64, error) {
	if _, err := s.node.ExecContext(ctx,
		n.id, fileID, n.kind, n.name, n.qn, n.parentName, n.signature,
		n.startByte, n.endByte, n.startLine, n.endLine,
		n.bodyHash, n.dispatch, n.localStart, n.localEnd, n.isTest,
		n.minArgs, n.paramCount, n.variadic, n.parameters, n.private, n.resultType, n.awaitedType, n.form); err != nil {
		return 0, err
	}
	result, err := s.ftsRow.ExecContext(ctx, n.id)
	if err != nil {
		return 0, err
	}
	rowID, err := result.LastInsertId()
	if err != nil {
		return 0, err
	}
	if _, err := s.fts.ExecContext(ctx, rowID, n.id, n.ftsName, n.ftsQN); err != nil {
		return 0, err
	}
	_, err = s.ftsTri.ExecContext(ctx, rowID, n.id, n.ftsTri)
	return rowID, err
}

// staleNodes selects a file's nodes (arg 1) except the kept ids (arg 2, a JSON array).
const staleNodes = `SELECT id FROM nodes WHERE file_id=? AND id NOT IN (SELECT value FROM json_each(?))`

// nodeIdentity is what a node's id is kept by across a reindex, together with
// its ordinal among the file's nodes of equal identity in nodeLess order. Changes
// to dispatch keep the node id but invalidate callers via nameSeqs.
func nodeIdentity(kind, qn, name string) string { return kind + "\x00" + qn + "\x00" + name }

// nodeOrderSQL / nodeLess are the one canonical node order (span start, outer
// first, then kind and qualified name) both reuseNodeIDs and nameSeqs number
// ordinals in.
const nodeOrderSQL = `n.start_byte, n.end_byte DESC, n.kind, n.qualified_name, n.id`

func nodeLess(a, b *nodeRow) bool {
	if a.startByte != b.startByte {
		return a.startByte < b.startByte
	}
	if a.endByte != b.endByte {
		return a.endByte > b.endByte
	}
	if a.kind != b.kind {
		return a.kind < b.kind
	}
	return a.qn < b.qn
}

// reuseNodeIDs gives each node of g the id of the file's existing node with the
// same identity and ordinal, rewriting g's edge sources and contains endpoints to
// match. The result maps each reused node ID to its FTS row ID.
func reuseNodeIDs(ctx context.Context, c store.Conn, fileID string, g fileGraph) (map[string]int64, error) {
	rows, err := c.QueryContext(ctx, `SELECT n.id, n.kind, n.qualified_name, n.name, r.fts_rowid
		 FROM nodes n JOIN node_fts_rows r ON r.node_id = n.id
		 WHERE n.file_id=? ORDER BY `+nodeOrderSQL, fileID)
	if err != nil {
		return nil, err
	}
	type existingNode struct {
		id    string
		rowID int64
	}
	old := map[string][]existingNode{}
	for rows.Next() {
		var prior existingNode
		var kind, qn, name string
		if err := rows.Scan(&prior.id, &kind, &qn, &name, &prior.rowID); err != nil {
			rows.Close()
			return nil, err
		}
		k := nodeIdentity(kind, qn, name)
		old[k] = append(old[k], prior)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	order := make([]int, len(g.nodes))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return nodeLess(&g.nodes[order[a]], &g.nodes[order[b]]) })
	kept := map[string]int64{}
	remap := map[string]string{}
	seen := map[string]int{}
	for _, i := range order {
		n := &g.nodes[i]
		k := nodeIdentity(n.kind, n.qn, n.name)
		ord := seen[k]
		seen[k]++
		if ord < len(old[k]) {
			prior := old[k][ord]
			remap[n.id] = prior.id
			n.id = prior.id
			kept[n.id] = prior.rowID
		}
	}
	for i := range g.edges {
		if s, ok := g.edges[i].src.(string); ok && remap[s] != "" {
			g.edges[i].src = remap[s]
		}
	}
	for i := range g.contains {
		cn := &g.contains[i]
		if o := remap[cn.parentID]; o != "" {
			cn.parentID = o
		}
		if o := remap[cn.childID]; o != "" {
			cn.childID = o
		}
	}
	return kept, nil
}
