package graph

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// indexBatchSize is how many parsed files share one write transaction. Grouping
// files amortizes the per-transaction overhead (connection checkout, BEGIN
// IMMEDIATE/COMMIT, statement preparation) that dominated the old one-tx-per-file
// path on large codebases. Parsing happens before the transaction opens, so the
// write lock is held only for the inserts.
const indexBatchSize = 128

// checkpointEvery is how many files may be written between WAL truncations during
// a reconcile. A large first index would otherwise let the WAL grow unbounded
// (every inserted row buffered until the next passive auto-checkpoint); flushing
// it periodically keeps peak on-disk size in check.
const checkpointEvery = 2000

type indexWrite uint8

const (
	// Unchanged files may need more than one independent backfill.
	replaceGraph     indexWrite = 0
	refreshSource    indexWrite = 1  // backfill the file index, no syntax tree needed
	refreshSearch    indexWrite = 2  // declaration documents and body forms
	refreshModules   indexWrite = 4  // relative imports and exports
	refreshReceivers indexWrite = 8  // ownership of separate implementation blocks
	refreshGoMethods indexWrite = 16 // Go package, receiver scopes and results
	refreshWebBases  indexWrite = 32 // script type exports and qualified bases
	refreshDerived              = refreshSearch | refreshModules | refreshReceivers | refreshGoMethods | refreshWebBases
)

// parsedFile is a file whose graph has been fully built (in a parse worker) and
// is awaiting its batched write. The built rows (graph) carry everything the
// writer needs, alongside the files-row metadata; the source bytes are not
// retained past construction, keeping the in-flight queue light.
type parsedFile struct {
	path        string
	lang        string
	graph       fileGraph
	write       indexWrite
	refresh     documentRefresh
	hash        string
	anchorHash  string
	mtime, size int64
	stat        sourceStat
	readFrom    int64 // when Read of the version began, Unix ns
	readTo      int64 // when it returned, Unix ns
	listed      listedVersion
}

// graphTokenKey prefixes the meta key holding a worktree's freshness token.
const graphTokenKey = "graph_token:"

// resolvePendingKey is the meta key marking that worktree has committed graph
// writes (or dropped indexes) whose resolution has not completed. It is set
// durably before the first destructive step of a mutating reconcile and cleared
// only after resolution succeeds, so a reconcile killed at ANY point — client
// cancellation, crash, power loss — leaves evidence the next reconcile acts on.
// Without it, an abort after the last file write produces an empty worklist next
// run, which would otherwise be indistinguishable from "nothing to do".
func resolvePendingKey(worktree string) string { return "graph_resolve_pending:" + worktree }

// waitingForIndex is the progress phase of a reconcile waiting for another
// process that indexes the same worktree.
const waitingForIndex = "waiting for another process to finish indexing this worktree"

// indexFileBase is the path, without extension, of worktree's index lock file
// and deferred-edit mark: beside the store, named by a hash of the worktree path.
func (e *Engine) indexFileBase(worktree string) string {
	return filepath.Join(filepath.Dir(e.st.Path()), "index-locks", sha256hex([]byte(worktree))[:16])
}

// indexLockPath is the file whose lock lets one process at a time index worktree.
func (e *Engine) indexLockPath(worktree string) string { return e.indexFileBase(worktree) + ".lock" }

// markBeforeWrites sets worktree's pending marker before a run that writes,
// unless the marker is already set.
func (e *Engine) markBeforeWrites(ctx context.Context, worktree string, writes, marked bool) error {
	if !writes || marked {
		return nil
	}
	return e.setResolvePending(ctx, worktree)
}

// resolvePending reports whether worktree has an interrupted reconcile to finish.
func (e *Engine) resolvePending(ctx context.Context, worktree string) (bool, error) {
	var pending bool
	err := e.st.DB.QueryRowContext(ctx,
		`SELECT EXISTS (SELECT 1 FROM meta WHERE key=? AND value <> '')`, resolvePendingKey(worktree)).Scan(&pending)
	return pending, err
}

func (e *Engine) setResolvePending(ctx context.Context, worktree string) error {
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		_, err := c.ExecContext(ctx,
			`INSERT INTO meta(key, value) VALUES (?, '1')
			 ON CONFLICT(key) DO UPDATE SET value = '1'`, resolvePendingKey(worktree))
		return err
	})
}

func (e *Engine) clearResolvePending(ctx context.Context, worktree string) error {
	return e.st.WriteTxIndex(ctx, func(c store.Conn) error {
		// A hook or a deferred pass can replace the graph without
		// publishing a Git token. An undo can then restore the exact
		// previous clean token. Retire that token atomically with the
		// marker. A distinct revision keeps the resolved graph available
		// to code maps without reusing an older architecture cache.
		if _, err := c.ExecContext(ctx, `UPDATE meta SET value=? WHERE key=? AND value<>''`,
			"changed:"+ids.New(), graphTokenKey+worktree); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx,
			`DELETE FROM meta WHERE key=?`, resolvePendingKey(worktree))
		return err
	})
}

// indexedFile is a file's stored content hash and stat.
type indexedFile struct {
	refreshTerms  termRefresh
	missingSource bool
	reparse       parserRefresh
	hash          string
	mtime, size   int64
	stat          sourceStat
}

// indexedFiles returns worktree's indexed files by path.
func (e *Engine) indexedFiles(ctx context.Context, worktree string) (map[string]indexedFile, error) {
	have := map[string]indexedFile{}
	rows, err := e.st.DB.QueryContext(ctx,
		`SELECT path, content_hash, mtime, size, inode, ctime_ns, refresh_terms, reparse,source_rowid IS NULL FROM files WHERE worktree=?`, worktree)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p string
		var r indexedFile
		if err := rows.Scan(&p, &r.hash, &r.mtime, &r.size, &r.stat.inode, &r.stat.ctime, &r.refreshTerms, &r.reparse, &r.missingSource); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		have[p] = r
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return have, nil
}

type indexJob struct {
	FileEntry
	verifyOnly bool // a matching hash needs no stat write, migration or edit acknowledgement
}

// worklistOf returns the files to check and all listed paths. A pending
// edit or an explicit forced run can reveal a change even when both
// size and mtime match the last index.
func worklistOf(entries []FileEntry, have map[string]indexedFile, edits map[string][]pendingEdit, force bool) (worklist []indexJob, seen map[string]bool) {
	// A cheap stat pre-check: the worklist is reported as the progress
	// total, and reading + hashing happens in pass 2.
	seen = map[string]bool{}
	for _, fe := range entries {
		// A conflicted Git path can appear once per stage.
		// Each file gets one source row and graph per transaction.
		if seen[fe.Path] {
			continue
		}
		seen[fe.Path] = true
		prev, known := have[fe.Path]
		verifyOnly := known && !prev.missingSource && prev.refreshTerms == 0 && prev.reparse == 0 &&
			prev.mtime == fe.Mtime && prev.size == fe.Size && prev.stat == fe.stat && len(edits[fe.Path]) == 0
		if !verifyOnly || force {
			worklist = append(worklist, indexJob{FileEntry: fe, verifyOnly: verifyOnly})
		}
	}
	return worklist, seen
}

// removeVanished deletes the graph of the indexed files the listing at
// listedAt did not find, and takes in the records of the edits that absence
// includes. It reports whether it deleted any file.
func (e *Engine) removeVanished(ctx context.Context, worktree string, have map[string]indexedFile, seen map[string]bool, listedAt int64) (bool, error) {
	// now before the load, as in creditBatch.
	now := e.clk.Now().UnixMilli()
	edits, err := e.pendingEdits(worktree)
	if err != nil {
		return false, err
	}
	var done []pendingEdit
	removed := false
	// CASCADE removes a file's nodes/edges; deleteFile drops its FTS rows, as
	// FTS5 is not linked.
	for p := range have {
		if seen[p] {
			continue
		}
		absent, err := e.absentAt(worktree, p, edits[p], listedAt)
		if err != nil {
			return false, err
		}
		d, at := creditOf(edits[p], "", absent, absent, listedVersion{}, now)
		if err := e.deleteFile(ctx, worktree, p, stamp{at: at, seen: msOf(absent), now: now}); err != nil {
			return false, err
		}
		done = append(done, d...)
		removed = true
	}
	// An edit of a path never indexed and gone by the listing: kept, its record
	// would credit a later re-creation of the path to its old session.
	for p, pes := range edits {
		if _, known := have[p]; known || seen[p] {
			continue
		}
		absent, err := e.absentAt(worktree, p, pes, listedAt)
		if err != nil {
			return false, err
		}
		d, _ := creditOf(pes, "", absent, absent, listedVersion{}, now)
		done = append(done, d...)
	}
	return removed, e.removeEdits(worktree, done)
}

// absentAt returns when path, which the listing that started at listedAt did
// not find, counts as seen absent (Unix ns). A listing takes time: an edit
// recorded at or after listedAt may come before the listing saw path gone
// (then the absence includes it) or after (the edit made path again). A
// fresh check tells them apart: path still absent counts as absent at the
// check; path present keeps listedAt and leaves the edit to the read its
// record brings.
func (e *Engine) absentAt(worktree, path string, edits []pendingEdit, listedAt int64) (int64, error) {
	if len(edits) == 0 || edits[len(edits)-1].At < listedAt {
		return listedAt, nil
	}
	checked := e.clk.Now().UnixNano()
	info, err := fileAt(worktree, path)
	if err != nil {
		return 0, err
	}
	if info == nil {
		return checked, nil
	}
	return listedAt, nil
}

// changedPaths includes new and modified files and any previously indexed
// paths that disappeared from the listing.
func changedPaths(worklist []indexJob, have map[string]indexedFile, seen map[string]bool) []string {
	paths := make([]string, 0, len(worklist))
	for _, fe := range worklist {
		paths = append(paths, fe.Path)
	}
	for path := range have {
		if !seen[path] {
			paths = append(paths, path)
		}
	}
	return paths
}

// Reconcile makes the worktree's graph match src: it (re)indexes new and changed
// files (mtime/size pre-check, then content-hash confirm), deletes removed files,
// and resolves name references. Unchanged files are skipped cheaply.
func (e *Engine) Reconcile(ctx context.Context, worktree string, src Source, opts ...ReconcileOption) error {
	return e.reconcile(ctx, worktree, src, nil, opts...)
}

// publish records a completed locked index. Keep this after every required
// phase succeeds and before the final checkpoint, including outside Git.
func (e *Engine) reconcile(ctx context.Context, worktree string, src Source, publish func([]FileEntry) error, opts ...ReconcileOption) error {
	var o reconcileOptions
	o.resolve(opts)

	// An interrupted previous reconcile (durable marker), a store whose secondary
	// indexes are physically missing (aborted bulk load, possibly under an older
	// binary that wrote no marker), or an explicit WithForce all force the
	// rebuild-indexes + full-resolve path below even when no file changed.
	marked, err := e.resolvePending(ctx, worktree)
	if err != nil {
		return err
	}
	pending := o.force || marked || e.graphIndexesMissing(ctx)

	listedAt := e.clk.Now().UnixNano()
	entries, err := src.List()
	if err != nil {
		return err
	}

	have, err := e.indexedFiles(ctx, worktree)
	if err != nil {
		return err
	}
	edits, err := e.pendingEdits(worktree)
	if err != nil {
		return err
	}
	// An interrupted run may have been verifying content despite unchanged
	// file stats. Recheck hashes on recovery before clearing its marker.
	worklist, seen := worklistOf(entries, have, edits, o.force || marked)

	// Capture names and inheritance once, immediately before the first
	// write. A migration or checkout can touch many files and change few.
	// Include deletions and every path the workers have yet to check.
	dirty := changedPaths(worklist, have, seen)
	var before dirtyState
	capture := func(touched []parsedFile) error {
		if pending || len(have) == 0 {
			return nil
		}
		paths := incrementalPaths(dirty, touched)
		if len(paths) == 0 {
			return nil
		}
		var err error
		before, err = e.captureDirty(ctx, worktree, paths)
		return err
	}

	// Set the pending marker durably BEFORE the first destructive step (the bulk
	// index drop, or the first batch write inside indexWorklist), so an abort at
	// any later point is detectable next run. A worklist of only-touched files
	// that all skip on content hash still pays the marker (it is cleared, without
	// a resolve, at the end); actual mutation cannot be known before parsing.
	willMutate := len(dirty) > 0
	// A forced run or an index rebuild rewrites the resolution even when no file changed, so it marks too.
	if err := e.markBeforeWrites(ctx, worktree, willMutate || pending, marked); err != nil {
		return err
	}

	if err := e.prepareBulkLoad(ctx, len(have), len(worklist)); err != nil {
		return err
	}

	o.progress.Start(len(worklist))
	changes, err := e.indexWorklist(ctx, worktree, src, worklist, listedAt, have, o.progress, capture)
	if err != nil {
		return err
	}

	removed, err := e.removeVanished(ctx, worktree, have, seen, listedAt)
	if err != nil {
		return err
	}
	changes.graph = changes.graph || removed
	for _, path := range dirty {
		if have[path].reparse == pythonOrderRefresh {
			changes.pythonOrder = true
			break
		}
	}
	resolved, err := e.resolveReconciled(ctx, worktree, changes, before, pending, o.progress)
	if err != nil {
		return err
	}
	// Every committed write is now resolved (or nothing was written at all):
	// drop the pending marker. Clearing any earlier would reopen the crash
	// window the marker exists to close.
	if willMutate || pending {
		if err := e.clearResolvePending(ctx, worktree); err != nil {
			return err
		}
	}
	refreshed, err := e.refreshSemantic(ctx, worktree, o.progress)
	if err != nil {
		return err
	}
	// Semantic tier (no-op unless an embedder is set): bring the vector index up
	// to date. Best-effort — a model error must not fail reconciliation, since
	// the lexical graph is already written and fully usable on its own.
	if e.emb != nil {
		_ = e.embedWorktree(ctx, worktree)
	}
	if publish != nil {
		if err := publish(entries); err != nil {
			return err
		}
	}
	// Flush the WAL once per mutating reconcile. The resolve phase writes the
	// most bytes of the whole run (edge updates, candidates, index rebuilds) and
	// lands AFTER the last in-loop checkpoint; without this, every completed
	// index leaves all of that in the WAL. Best-effort: TRUNCATE yields to
	// concurrent readers, and the Stop hook retries at the next idle boundary.
	if resolved || refreshed || publish != nil {
		_ = e.st.Checkpoint(ctx)
	}
	o.progress.Done()
	return nil
}

// resolveReconciled reports whether the graph needed a resolution pass.
// Keep the durable pending marker until all such passes have succeeded.
func (e *Engine) resolveReconciled(ctx context.Context, worktree string, changes indexChanges, before dirtyState, pending bool, progress Progress) (bool, error) {
	// Resolution depends only on the stored nodes/edges. If this reconcile changed
	// nothing (e.g. the freshness token moved but no source file did), the existing
	// resolution is still correct — skip the full-worktree re-resolve. A pending
	// recovery (or WithForce) overrides that: the store's resolution is suspect, so
	// resolve even with an empty worklist.
	bindings := changes.modules != 0 || len(changes.exports) > 0 || changes.webBases || changes.goMethods > 0 || changes.rustMethods || changes.pythonOrder
	if !changes.graph && !bindings && !pending {
		return false, nil
	}
	// Ensure the secondary indexes exist before resolving (Resolve keys on
	// idx_nodes_name / idx_type_bindings_file_name / ...). After a bulk first
	// index this rebuilds, in one pass each, the indexes dropped above; otherwise
	// it is a cheap IF NOT EXISTS no-op that also self-heals a store left without
	// them by a crash between the drop and this rebuild.
	if err := e.createGraphSecondaryIndexes(ctx); err != nil {
		return false, err
	}
	if changes.graph || pending {
		if err := e.resolveChanges(ctx, worktree, before, progress); err != nil {
			return false, err
		}
	}
	// If an upgrade coincides with an edit, its metadata may
	// affect calls outside the dirty files' resolution scope.
	if bindings && !pending && (!changes.graph || len(before.paths) > 0) {
		progress.Phase("resolving module calls")
		if err := e.resolveModuleRefresh(ctx, worktree, changes); err != nil {
			return false, err
		}
	}
	return true, nil
}

type indexChanges struct {
	graph       bool           // replaced or removed a file graph
	goMethods   int            // refreshed Go file count
	rustMethods bool           // refreshed Rust impl ownership
	pythonOrder bool           // revisit calls through multiple Python bases
	webBases    bool           // updated existing script base clauses
	modules     moduleFamilies // added metadata to existing call sites
	exports     []string       // module keys with an export-only refresh
}

// indexWorklist reads, parses, and writes every file in worklist, parsing in a
// worker pool and writing from a single goroutine in batched transactions.
// Report changes to the graph separately from stat and search-only updates.
// Only graph changes need reference resolution.
func (e *Engine) indexWorklist(ctx context.Context, worktree string, src Source,
	worklist []indexJob, listedAt int64, have map[string]indexedFile, prog Progress, capture func([]parsedFile) error) (indexChanges, error) {
	if len(worklist) == 0 {
		return indexChanges{}, capture(nil) // deletions only
	}

	read, done, err := openWorklistReader(src)
	if err != nil {
		return indexChanges{}, err
	}
	defer done() // results is drained after the last worker exits

	// outcome is a worker's result for one file: a parsed graph to write, a skip
	// (content unchanged / unparseable), or an error.
	type outcome struct {
		pf    parsedFile
		skip  bool
		touch bool
		err   error
	}
	readParse := func(job indexJob) outcome {
		fe := job.FileEntry
		from := e.clk.Now().UnixNano()
		content, err := read(fe.Path)
		to := e.clk.Now().UnixNano()
		if err != nil {
			return outcome{err: err}
		}
		hash := sha256hex(content)
		prev := have[fe.Path]
		unchanged := prev.hash == hash
		if unchanged && job.verifyOnly {
			return outcome{skip: true}
		}
		listed := listedOf(fe, listedAt, len(content))
		touch := func() outcome {
			// Content identical (the mtime moved, or a pending record forced the
			// read): refresh the stored stat so the next reconcile's cheap
			// pre-check skips it instead of re-hashing it (and counting it as
			// dirty), and take in the records of the edits this version includes.
			pf := parsedFile{
				path: fe.Path, hash: hash, mtime: fe.Mtime, size: fe.Size, stat: fe.stat, readFrom: from, readTo: to,
				listed: listed,
			}
			if prev.missingSource {
				pf.write = refreshSource
				pf.graph.source = sourceTags(fe.Path, content)
				return outcome{pf: pf}
			}
			return outcome{skip: true, touch: true, pf: pf}
		}
		refresh := unchanged && prev.refreshTerms.required(fe.Path, content)
		reparse := unchanged && prev.reparse.needsParse(fe.Path, content)
		if unchanged && !refresh && !reparse {
			return touch()
		}
		lang, ok := parse.LangForExt(fe.Path)
		if !ok {
			return outcome{skip: true} // not parseable (List normally filters these out)
		}
		res, err := e.reg.ParseFile(lang, fe.Path, content)
		if err != nil {
			return outcome{err: err}
		}
		// An older pending grammar upgrade may also supply module data.
		goMethods := reparse && lang == "go" && (prev.reparse == goMethodRefresh || prev.reparse == moduleRefresh)
		modules := reparse && prev.reparse != goMethodRefresh && prev.reparse != webBaseRefresh &&
			(prev.reparse != reexportRefresh || parse.MayReexport(content)) &&
			(lang == "go" || lang == "python" || len(moduleSpecifiers(fe.Path)) != 0)
		webBases := reparse && res.HasWebBases()
		receivers := reparse && prev.reparse == receiverRefresh && lang == "rust"
		if reparse && prev.reparse.affects(res, content) {
			unchanged = false
		} else if unchanged && !refresh && !modules && !receivers && !goMethods && !webBases {
			return touch()
		}
		// Build the full graph here, in the parse worker, so the serial writer only
		// binds and inserts (graph construction is otherwise the writer's CPU floor).
		g, err := buildFileGraph(fe.Path, content, res)
		if err != nil {
			return outcome{err: err}
		}
		pf := parsedFile{
			path: fe.Path, lang: res.Language, graph: g,
			hash: hash, anchorHash: anchorHashFor(content, hash), mtime: fe.Mtime, size: fe.Size, stat: fe.stat, readFrom: from, readTo: to,
			listed: listed,
		}
		if unchanged {
			if modules {
				pf.write |= refreshModules
			}
			if webBases {
				pf.write |= refreshWebBases
			}
			if receivers {
				pf.write |= refreshReceivers
			}
			if goMethods {
				pf.write |= refreshGoMethods
			}
			if refresh || prev.missingSource {
				pf.write |= refreshSource
			}
			if refresh {
				pf.refresh = prev.refreshTerms.documents(fe.Path, content, res, pf.graph.nodes)
				if pf.refresh.forms || len(pf.refresh.rows) > 0 {
					pf.write |= refreshSearch
				}
			}
		}
		return outcome{pf: pf}
	}

	// Tree-sitter runs in C, outside the Go scheduler. Bound the worker
	// count by the runtime CPU budget too, including Linux cgroup quotas.
	nworkers := max(1, min(runtime.GOMAXPROCS(0), runtime.NumCPU(), len(worklist)))

	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan indexJob)
	// The writer drains results into a batch, then stops draining for the ~0.4s it
	// holds the write lock flushing that batch. With only nworkers of buffer the
	// pool fills it and stalls for the rest of every flush — on a large first index
	// that idled the parse cores ~50% of wall. Buffer several batches so the workers
	// keep parsing the next batches ahead while the writer flushes the current one;
	// the pool then runs continuously and the serial writer becomes the sole floor.
	results := make(chan outcome, min(4*indexBatchSize, len(worklist)))
	var wg sync.WaitGroup
	for range nworkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for fe := range jobs {
				select {
				case results <- readParse(fe):
				case <-wctx.Done():
					return
				}
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, fe := range worklist {
			select {
			case jobs <- fe:
			case <-wctx.Done():
				return
			}
		}
	}()
	go func() { wg.Wait(); close(results) }()

	// Single writer: batch parsed graphs into one transaction each (prepared
	// statements reused across the batch) and truncate the WAL periodically.
	batch := make([]parsedFile, 0, indexBatchSize)
	sinceCheckpoint := 0
	var changes indexChanges
	var touched []parsedFile
	flush := func() error {
		if capture != nil {
			if err := capture(touched); err != nil {
				return err
			}
			capture = nil
		}
		if len(batch) == 0 {
			return nil
		}
		err := e.writeIndexBatch(ctx, worktree, batch)
		if errors.Is(err, errChangedDeclarations) {
			// A mismatched parser or incomplete old graph needs a regular
			// reindex. The refresh transaction has already rolled back.
			for i := range batch {
				if batch[i].write&refreshDerived != 0 {
					batch[i].write = replaceGraph
				}
			}
			changes.graph = true
			err = e.writeIndexBatch(ctx, worktree, batch)
		}
		if err != nil {
			return err
		}
		sinceCheckpoint += len(batch)
		batch = batch[:0]
		if sinceCheckpoint >= checkpointEvery {
			sinceCheckpoint = 0
			_ = e.st.Checkpoint(ctx) // best-effort: bound WAL growth
		}
		return nil
	}

	var indexErr error
	for out := range results {
		if out.err != nil {
			if indexErr == nil {
				indexErr = out.err
				cancel() // stop the pool; drain the rest below
			}
			continue
		}
		prog.Inc()
		if out.skip {
			if out.touch {
				touched = append(touched, out.pf)
			}
			continue
		}
		batch = append(batch, out.pf)
		if out.pf.write&refreshGoMethods != 0 {
			changes.goMethods++
		}
		if out.pf.write&refreshReceivers != 0 {
			changes.rustMethods = true
		}
		changes.graph = changes.graph || out.pf.write == replaceGraph || changes.goMethods > maxIncrementalDirty
		if out.pf.write&refreshWebBases != 0 {
			changes.webBases = true
			if out.pf.write&refreshModules == 0 && len(out.pf.graph.module.reexports) > 0 {
				changes.exports = append(changes.exports, out.pf.graph.module.paths...)
			}
		}
		if out.pf.write&refreshModules != 0 {
			if have[out.pf.path].reparse == reexportRefresh {
				changes.exports = append(changes.exports, out.pf.graph.module.paths...)
			} else {
				changes.modules |= moduleFamily(out.pf.lang)
			}
		}
		if len(batch) >= indexBatchSize {
			if err := flush(); err != nil {
				indexErr = err
				cancel()
				break
			}
		}
	}
	if indexErr != nil {
		for range results { // unblock any in-flight workers so they can exit
		}
		return indexChanges{}, indexErr
	}
	if err := flush(); err != nil {
		return indexChanges{}, err
	}
	return changes, e.touchFiles(ctx, worktree, touched)
}

// writeIndexBatch applies all parsed graphs in one writer transaction. Only
// after it commits can the corresponding deferred edits be acknowledged.
func (e *Engine) writeIndexBatch(ctx context.Context, worktree string, batch []parsedFile) error {
	now := e.clk.Now().UnixMilli()
	stamps, done, err := e.creditBatch(worktree, batch, now)
	if err != nil {
		return err
	}
	var count int64
	for i := range batch {
		if batch[i].write == replaceGraph {
			count += batch[i].graph.internalIDs()
		} else if batch[i].write&refreshGoMethods != 0 {
			count += int64(len(batch[i].graph.bindings))
		}
	}
	if err := e.st.WriteTxIndex(ctx, func(c store.Conn) error {
		st, err := prepareWriteStmts(ctx, c, count)
		if err != nil {
			return err
		}
		defer st.Close()
		return st.writeFiles(ctx, c, worktree, batch, stamps)
	}); err != nil {
		return err
	}
	return e.removeEdits(worktree, done)
}

// touchFiles stores the new stat of files whose content is unchanged.
func (e *Engine) touchFiles(ctx context.Context, worktree string, touched []parsedFile) error {
	if len(touched) == 0 {
		return nil
	}
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		stmt, err := c.PrepareContext(ctx,
			`UPDATE files SET mtime=?, size=?, inode=?, ctime_ns=?, refresh_terms=0, reparse=0 WHERE worktree=? AND path=?`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, pf := range touched {
			if _, err := stmt.ExecContext(ctx, pf.mtime, pf.size, pf.stat.inode, pf.stat.ctime, worktree, pf.path); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	return e.takeInTouched(worktree, touched)
}

// ReconcileIfStale reconciles only when the worktree's git token differs from the
// token stored at the last reconcile. An empty token (non-git worktree) always
// reconciles. On a successful reconcile it records the new token. This makes
// query-time freshness cheap: an unchanged worktree skips the file walk entirely.
//
// The git token folds in the same file stats as Reconcile for every dirty
// file. On Linux and macOS these include inode and status change time to
// catch replacements that preserve mtime and size. A stat check can still
// miss changes, e.g. on a coarse filesystem. Post-edit hooks bypass the
// shortcut for files they report. WithForce bypasses it for every file.
//
// While another process indexes the worktree it waits for that process, then
// re-checks freshness, so the work is done once. Before it returns it takes in
// the edits the post-edit hook left to it, each with the time its change counts
// at (see ReindexFileIncremental).
func (e *Engine) ReconcileIfStale(ctx context.Context, worktree string, src Source, token string, opts ...ReconcileOption) error {
	// Protect a returning worktree before checking freshness. An existing
	// recent mark already excludes it from a sweep, so a current index can
	// finish without competing for the SQLite writer or flushing the WAL.
	if err := e.NoteUsed(ctx, worktree); err != nil {
		return err
	}
	var o reconcileOptions
	o.resolve(opts)
	// A matching token alone is not proof of health: a reconcile that died
	// mid-recovery leaves the pending marker (or physically missing indexes)
	// behind a token an earlier run stamped. A migration can also queue documents.
	// Each is a microsecond point lookup, keeping the per-query check cheap.
	if !o.force && e.graphFresh(ctx, worktree, token) {
		return nil
	}
	// Session starts, MCP servers and CLI commands of several sessions share the
	// store; two of them indexing one worktree at once would do the work twice.
	release, err := store.LockFile(ctx, e.indexLockPath(worktree), func() { o.progress.Phase(waitingForIndex) })
	if err != nil {
		return err
	}
	src = inAttempt(src, ids.New())
	err = e.reconcileLocked(ctx, worktree, src, token, o.force, opts...)
	return e.finishLocked(ctx, worktree, src, release, err)
}

// ErrIndexing is ReconcileIfIdle's answer while another process indexes the
// worktree; that process brings it up to date.
var ErrIndexing = errors.New("another process is indexing this worktree")

// ReconcileIfIdle is ReconcileIfStale for a caller that must not wait. While
// another process indexes worktree it returns ErrIndexing at once, having run
// no git command and written nothing: that process may hold the store's write
// lock for a whole resolve. Otherwise it reads the worktree's git state (token)
// only once it holds the index lock, so a git call that hangs keeps the lock
// and every later caller moves on instead of hanging in the same call. token
// gets the attempt's marker (see AttemptEnv) for its git calls.
func (e *Engine) ReconcileIfIdle(ctx context.Context, worktree string, src Source, token func(attempt string) string, opts ...ReconcileOption) error {
	release, ok, err := store.TryLockFile(e.indexLockPath(worktree))
	if err != nil {
		return err
	}
	if !ok {
		return ErrIndexing
	}
	attempt := ids.New()
	src = inAttempt(src, attempt)
	var o reconcileOptions
	o.resolve(opts)
	// As in ReconcileIfStale, the mark comes before the reconcile's reads, so a
	// concurrent prune of this worktree stops.
	err = e.NoteUsed(ctx, worktree)
	if err == nil {
		err = e.reconcileLocked(ctx, worktree, src, token(attempt), o.force, opts...)
	}
	return e.finishLocked(ctx, worktree, src, release, err)
}

// finishLocked ends a ReconcileIfStale or ReconcileIfIdle run that holds worktree's index lock,
// given the run's error so far.
func (e *Engine) finishLocked(ctx context.Context, worktree string, src Source, release func(), err error) error {
	if err == nil {
		// An edit the post-edit hook left to the lock holder goes in before this run ends.
		err = e.drainDeferred(ctx, worktree, src)
	}
	release()
	// After the release: a post-edit hook that found the lock held left its edit
	// to the holder.
	return errors.Join(err, e.takeDeferred(ctx, worktree))
}

// reconcileLocked is ReconcileIfStale's work under worktree's index lock.
func (e *Engine) reconcileLocked(ctx context.Context, worktree string, src Source, token string, force bool, opts ...ReconcileOption) error {
	// The process this one waited for may have just indexed this same state.
	if !force {
		if s, current := e.currentIndex(ctx, worktree, token); current {
			if !s.needsDocuments() {
				return nil
			}
			// A schema upgrade or a switch from fast mode needs only
			// the graph already on disk. Avoid even listing the checkout.
			var o reconcileOptions
			o.resolve(opts)
			o.progress.Start(0)
			if _, err := e.refreshSemantic(ctx, worktree, o.progress); err != nil {
				return err
			}
			_ = e.st.Checkpoint(ctx)
			o.progress.Done()
			return nil
		}
	}
	// A lost count only understates the runs; the index itself goes ahead.
	_ = e.led.Incr(ctx, "lifetime", "graph_index_runs", 1)
	if token == "" {
		if err := e.markBuiltIfFinished(ctx, worktree); err != nil {
			return err
		}
	}
	return e.reconcile(ctx, worktree, src, func(listed []FileEntry) error {
		if token == "" {
			// Outside Git a partial first index also has file rows. A
			// completed build mark lets the next session skip the wait.
			return e.writeBuilt(ctx, worktree)
		}
		// The initial Git check can precede a wait for another indexer.
		// Do not certify this graph if the checkout moved in the meantime.
		if git, ok := src.(gitSource); ok && !git.matches(ctx, token, listed) {
			return ctx.Err()
		}
		return e.st.WriteTxIndex(ctx, func(c store.Conn) error {
			_, err := c.ExecContext(ctx,
				`INSERT INTO meta(key, value) VALUES (?, ?)
				 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
				graphTokenKey+worktree, token)
			return err
		})
	}, opts...)
}

// markBuiltIfFinished writes worktree's built mark when its stored graph, outside
// git, is a finished index without one. An earlier version wrote no built mark
// outside git, and a refresh's pending marker would hide that this graph
// finished, sending session starts to the first-index wait.
func (e *Engine) markBuiltIfFinished(ctx context.Context, worktree string) error {
	s, err := readIndexState(ctx, e.st.DB, worktree)
	if err != nil || s.built {
		return err
	}
	done, err := codeMapDone(ctx, e.st.DB, worktree, true, s)
	if err != nil || !done {
		return err
	}
	return e.writeBuilt(ctx, worktree)
}

// writeBuilt writes worktree's built mark.
func (e *Engine) writeBuilt(ctx context.Context, worktree string) error {
	return e.st.WriteTxIndex(ctx, func(c store.Conn) error {
		_, err := c.ExecContext(ctx,
			`INSERT INTO meta(key, value) VALUES (?, '1') ON CONFLICT(key) DO NOTHING`, builtKey(worktree))
		return err
	})
}

// builtKey is the meta key marking that an index of worktree outside git
// finished once. A finished reconcile writes it, and so does a reconcile that
// finds an earlier finished graph without the mark.
func builtKey(worktree string) string { return "graph_built:" + worktree }

// IndexRunning reports whether a process holds worktree's index lock right now.
// It takes the lock shared without waiting, so it never stops an index from
// starting for longer than the probe.
func (e *Engine) IndexRunning(worktree string) (bool, error) {
	release, ok, err := store.TryShareLockFile(e.indexLockPath(worktree))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ok {
		release()
		return false, nil
	}
	return true, nil
}
