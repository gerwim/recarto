package graph

import (
	"context"
	"database/sql"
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

// parsedFile is a file whose graph has been fully built (in a parse worker) and
// is awaiting its batched write. The built rows (graph) carry everything the
// writer needs, alongside the files-row metadata; the source bytes are not
// retained past construction, keeping the in-flight queue light.
type parsedFile struct {
	path        string
	lang        string
	graph       fileGraph
	hash        string
	anchorHash  string
	mtime, size int64
	readFrom    int64 // when Read of the version began, Unix ns
	readTo      int64 // when it returned, Unix ns
	listed      listedVersion
}

// Reconcile makes the worktree's graph match src: it (re)indexes new and changed
// files (mtime/size pre-check, then content-hash confirm), deletes removed files,
// and resolves name references. Unchanged files are skipped cheaply.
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
func (e *Engine) resolvePending(ctx context.Context, worktree string) bool {
	var v string
	_ = e.st.DB.QueryRowContext(ctx,
		`SELECT value FROM meta WHERE key=?`, resolvePendingKey(worktree)).Scan(&v)
	return v != ""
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
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		_, err := c.ExecContext(ctx,
			`DELETE FROM meta WHERE key=?`, resolvePendingKey(worktree))
		return err
	})
}

// indexedFile is a file's stored content hash and stat.
type indexedFile struct {
	hash        string
	mtime, size int64
}

// indexedFiles returns worktree's indexed files by path.
func (e *Engine) indexedFiles(ctx context.Context, worktree string) (map[string]indexedFile, error) {
	have := map[string]indexedFile{}
	rows, err := e.st.DB.QueryContext(ctx,
		`SELECT path, content_hash, mtime, size FROM files WHERE worktree=?`, worktree)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var p string
		var r indexedFile
		if err := rows.Scan(&p, &r.hash, &r.mtime, &r.size); err != nil {
			return nil, errors.Join(err, rows.Close())
		}
		have[p] = r
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	return have, nil
}

// worklistOf splits entries into the files that may have changed since they
// were indexed, and returns the listed paths. A file with a pending edit is
// read even when its stat matches: the edit may have kept its size and its
// mtime to the millisecond.
func worklistOf(entries []FileEntry, have map[string]indexedFile, edits map[string][]pendingEdit) (worklist []FileEntry, seen map[string]bool) {
	// A cheap mtime/size pre-check: the worklist is reported as the progress
	// total, and reading + hashing happens in pass 2.
	seen = map[string]bool{}
	for _, fe := range entries {
		seen[fe.Path] = true
		prev, known := have[fe.Path]
		if known && prev.mtime == fe.Mtime && prev.size == fe.Size && len(edits[fe.Path]) == 0 {
			continue
		}
		worklist = append(worklist, fe)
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

func (e *Engine) Reconcile(ctx context.Context, worktree string, src Source, opts ...ReconcileOption) error {
	var o reconcileOptions
	o.resolve(opts)

	// An interrupted previous reconcile (durable marker), a store whose secondary
	// indexes are physically missing (aborted bulk load, possibly under an older
	// binary that wrote no marker), or an explicit WithForce all force the
	// rebuild-indexes + full-resolve path below even when no file changed.
	marked := e.resolvePending(ctx, worktree)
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
	worklist, seen := worklistOf(entries, have, edits)

	// The dirty set drives incremental resolve: the paths this reconcile rewrites
	// (worklist) plus the paths it deletes. A reconcile over an already-indexed
	// worktree (have non-empty) that touches only a bounded number of files can
	// re-resolve just the affected edges instead of the whole worktree (see
	// ResolveIncremental); a first index, or a sweeping change, takes the full path.
	dirtyPaths := make([]string, 0, len(worklist))
	for _, fe := range worklist {
		dirtyPaths = append(dirtyPaths, fe.Path)
	}
	deletions := 0
	for p := range have {
		if !seen[p] {
			dirtyPaths = append(dirtyPaths, p)
			deletions++
		}
	}
	// Incremental resolve trusts the store's existing resolution as its baseline;
	// a pending recovery means that baseline is incomplete (Resolve nulls call
	// edges before rebuilding them), so recovery always takes the full path.
	incremental := !pending && len(have) > 0 && len(dirtyPaths) > 0 && len(dirtyPaths) <= maxIncrementalDirty
	// Pre-edit signals, captured BEFORE the rewrite deletes the old rows: the name
	// sequences of a dirty file (so a removed/renamed symbol still re-resolves the
	// edges that pointed at it), the targets of the bases the rewrite re-creates or
	// unlinks (so a call inherited through one that moves re-resolves too), and its
	// `extends` edges (so structureChanged can re-scope a changed base's methods or
	// resolve fully — see ResolveIncremental).
	var old dirtyState
	var oldExtends map[string]struct{}
	if incremental {
		var err error
		if old, err = e.captureDirty(ctx, worktree, dirtyPaths); err != nil {
			return err
		}
		if oldExtends, err = e.extendsSigForPaths(ctx, worktree, dirtyPaths); err != nil {
			return err
		}
	}

	// Pass 2: read + parse worklist files concurrently (tree-sitter parsing is
	// CPU-bound and embarrassingly parallel), then write the extracted graph in
	// serialized batches. A worker pool feeds a single writer, since SQLite has one
	// writer; this keeps every core busy parsing while the lock is held only for
	// inserts. mutated records whether the graph actually changed (so an unchanged
	// worktree can skip the expensive Resolve pass).
	// A fresh index of a large repo bulk-writes ~1M rows. Dropping the secondary
	// indexes first and rebuilding them once over the finished tables (below, before
	// Resolve) avoids per-row index maintenance across all those inserts — ~40%
	// faster writes / ~12% faster first index on graphql-platform. Gated to a true
	// first index (no rows yet) of a large repo, so incremental reindexes — which
	// would pay a full rebuild to touch a few files — keep maintaining indexes inline.
	// Set the pending marker durably BEFORE the first destructive step (the bulk
	// index drop, or the first batch write inside indexWorklist), so an abort at
	// any later point is detectable next run. A worklist of only-touched files
	// that all skip on content hash still pays the marker (it is cleared, without
	// a resolve, at the end); actual mutation cannot be known before parsing.
	willMutate := len(worklist) > 0 || deletions > 0
	// A forced run or an index rebuild rewrites the resolution even when no file changed, so it marks too.
	if err := e.markBeforeWrites(ctx, worktree, willMutate || pending, marked); err != nil {
		return err
	}

	// Bulk-load only when the WHOLE store is empty, not just this worktree: the
	// secondary indexes are shared by every worktree in the per-repo store, so
	// dropping them during the first index of an ADDITIONAL worktree would make
	// every other worktree's queries full-scan for the entire run — and the
	// rebuild would pay for all worktrees' rows, not just this one's. (The ~40%
	// write win was measured on a truly empty store.)
	storeEmpty := false
	if len(have) == 0 {
		var one int
		storeEmpty = errors.Is(
			e.st.DB.QueryRowContext(ctx, `SELECT 1 FROM files LIMIT 1`).Scan(&one),
			sql.ErrNoRows)
	}
	bulkLoad := storeEmpty && len(worklist) > bulkLoadMinFiles
	if bulkLoad {
		if err := e.dropGraphSecondaryIndexes(ctx); err != nil {
			return err
		}
	}

	o.progress.Start(len(worklist))
	mutated := false
	if len(worklist) > 0 {
		wrote, err := e.indexWorklist(ctx, worktree, src, worklist, listedAt,
			func(path string) (prevHash string, known bool) {
				r, ok := have[path]
				return r.hash, ok
			}, o.progress)
		if err != nil {
			return err
		}
		mutated = wrote
	}

	removed, err := e.removeVanished(ctx, worktree, have, seen, listedAt)
	if err != nil {
		return err
	}
	mutated = mutated || removed
	// Resolution depends only on the stored nodes/edges. If this reconcile changed
	// nothing (e.g. the freshness token moved but no source file did), the existing
	// resolution is still correct — skip the full-worktree re-resolve. A pending
	// recovery (or WithForce) overrides that: the store's resolution is suspect, so
	// resolve even with an empty worklist.
	if mutated || pending {
		// Ensure the secondary indexes exist before resolving (Resolve keys on
		// idx_nodes_name / idx_type_bindings_file_name / ...). After a bulk first
		// index this rebuilds, in one pass each, the indexes dropped above; otherwise
		// it is a cheap IF NOT EXISTS no-op that also self-heals a store left without
		// them by a crash between the drop and this rebuild.
		if err := e.createGraphSecondaryIndexes(ctx); err != nil {
			return err
		}
		// Incremental resolve is exact while a dirty file's interface/base structure
		// is unchanged (ResolveIncremental); a changed non-Python `extends` edge
		// re-scopes the dispatch through that class by its methods (structureChanged's
		// derived), and a changed Python base or a Python module others name resolves
		// fully.
		useIncremental := incremental
		var derived []string
		if useIncremental {
			newExtends, err := e.extendsSigForPaths(ctx, worktree, dirtyPaths)
			if err != nil {
				return err
			}
			full, d, err := e.structureChanged(ctx, worktree, oldExtends, newExtends)
			if err != nil {
				return err
			}
			useIncremental, derived = !full, d
		}
		if useIncremental {
			// The incremental path has no sub-phases of its own; announce the base
			// "resolving references" label so observers (progress bar, MCP freshness
			// hint, the crash-safety cancel hook) still see the resolve stage begin.
			// A full Resolve emits the base label (and its sub-phases) itself.
			o.progress.Phase("resolving references")
			if err := e.ResolveIncremental(ctx, worktree, dirtyPaths, old, derived); err != nil {
				return err
			}
		} else if err := e.Resolve(ctx, worktree, o.progress); err != nil {
			return err
		}
	}
	// Every committed write is now resolved (or nothing was written at all):
	// drop the pending marker. Clearing any earlier would reopen the crash
	// window the marker exists to close.
	if willMutate || pending {
		if err := e.clearResolvePending(ctx, worktree); err != nil {
			return err
		}
	}
	// Semantic tier (no-op unless an embedder is set): bring the vector index up
	// to date. Best-effort — a model error must not fail reconciliation, since
	// the lexical graph is already written and fully usable on its own.
	if e.emb != nil {
		_ = e.embedWorktree(ctx, worktree)
	}
	// Flush the WAL once per mutating reconcile. The resolve phase writes the
	// most bytes of the whole run (edge updates, candidates, index rebuilds) and
	// lands AFTER the last in-loop checkpoint; without this, every completed
	// index leaves all of that in the WAL. Best-effort: TRUNCATE yields to
	// concurrent readers, and the Stop hook retries at the next idle boundary.
	if mutated || pending {
		_ = e.st.Checkpoint(ctx)
	}
	o.progress.Done()
	return nil
}

// indexWorklist reads, parses, and writes every file in worklist, parsing in a
// worker pool and writing from a single goroutine in batched transactions. It
// reports one progress tick per file and returns whether any file was actually
// (re)written (a worklist entry whose content turned out identical writes
// nothing). prevHash looks up a path's last-indexed content hash for the cheap
// "mtime moved but bytes unchanged" skip.
func (e *Engine) indexWorklist(ctx context.Context, worktree string, src Source,
	worklist []FileEntry, listedAt int64, prevHash func(path string) (string, bool), prog Progress) (bool, error) {

	// outcome is a worker's result for one file: a parsed graph to write, a skip
	// (content unchanged / unparseable), or an error.
	type outcome struct {
		pf    parsedFile
		skip  bool
		touch bool
		err   error
	}
	readParse := func(fe FileEntry) outcome {
		from := e.clk.Now().UnixNano()
		content, err := src.Read(fe.Path)
		to := e.clk.Now().UnixNano()
		if err != nil {
			return outcome{err: err}
		}
		listed := listedOf(fe, listedAt, len(content))
		hash := sha256hex(content)
		if prev, known := prevHash(fe.Path); known && prev == hash {
			// Content identical (the mtime moved, or a pending record forced the
			// read): refresh the stored stat so the next reconcile's cheap
			// pre-check skips it instead of re-hashing it (and counting it as
			// dirty), and take in the records of the edits this version includes.
			return outcome{skip: true, touch: true, pf: parsedFile{
				path: fe.Path, hash: hash, mtime: fe.Mtime, size: fe.Size, readFrom: from, readTo: to,
				listed: listed,
			}}
		}
		lang, ok := parse.LangForExt(fe.Path)
		if !ok {
			return outcome{skip: true} // not parseable (List normally filters these out)
		}
		res, err := e.reg.ParseFile(lang, fe.Path, content)
		if err != nil {
			return outcome{err: err}
		}
		// Build the full graph here, in the parse worker, so the serial writer only
		// binds and inserts (graph construction is otherwise the writer's CPU floor).
		return outcome{pf: parsedFile{
			path: fe.Path, lang: lang, graph: buildFileGraph(content, res),
			hash: hash, anchorHash: NormalizedFileHash(content), mtime: fe.Mtime, size: fe.Size, readFrom: from, readTo: to,
			listed: listed,
		}}
	}

	nworkers := max(1, min(runtime.NumCPU(), len(worklist)))

	wctx, cancel := context.WithCancel(ctx)
	defer cancel()
	jobs := make(chan FileEntry)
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
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		now := e.clk.Now().UnixMilli()
		ats, done, err := e.creditBatch(worktree, batch, now)
		if err != nil {
			return err
		}
		if err := e.st.WriteTx(ctx, func(c store.Conn) error {
			st, err := prepareWriteStmts(ctx, c)
			if err != nil {
				return err
			}
			defer st.Close()
			for i, pf := range batch {
				if err := e.writeFileGraph(ctx, c, st, worktree, pf.path, pf.lang,
					pf.graph, pf.hash, pf.anchorHash, pf.mtime, pf.size, stamp{at: ats[i], seen: msOf(pf.readFrom), now: now}); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
		if err := e.removeEdits(worktree, done); err != nil {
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

	wrote := false
	var indexErr error
	var touched []parsedFile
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
		wrote = true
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
		return false, indexErr
	}
	if err := flush(); err != nil {
		return false, err
	}
	return wrote, e.touchFiles(ctx, worktree, touched)
}

// touchFiles stores the new stat of files whose content is unchanged.
func (e *Engine) touchFiles(ctx context.Context, worktree string, touched []parsedFile) error {
	if len(touched) == 0 {
		return nil
	}
	if err := e.st.WriteTx(ctx, func(c store.Conn) error {
		for _, pf := range touched {
			if _, err := c.ExecContext(ctx,
				`UPDATE files SET mtime=?, size=? WHERE worktree=? AND path=?`,
				pf.mtime, pf.size, worktree, pf.path); err != nil {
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
// The git token (see WorktreeToken) folds in the mtime+size of every dirty file,
// making it exactly as precise as Reconcile's own mtime/size pre-check: even
// re-editing an ALREADY-dirty file (whose porcelain line stays "M <path>") bumps
// the token and triggers a reconcile. The only residual gap is a re-edit that
// leaves both mtime and size byte-for-byte identical, which a real write does not
// produce.
//
// While another process indexes the worktree it waits for that process, then
// re-checks freshness, so the work is done once. Before it returns it takes in
// the edits the post-edit hook left to it, each with the time its change counts
// at (see ReindexFileIncremental).
func (e *Engine) ReconcileIfStale(ctx context.Context, worktree string, src Source, token string, opts ...ReconcileOption) error {
	// The mark comes before the freshness check and the reconcile's reads, so a
	// sweep pruning this worktree concurrently sees it and stops (see PruneWorktree).
	if err := e.MarkUsed(ctx, worktree); err != nil {
		return err
	}
	var o reconcileOptions
	o.resolve(opts)
	// A matching token alone is not proof of health: a reconcile that died
	// mid-recovery leaves the pending marker (or physically missing indexes)
	// behind a token an earlier run stamped, so graphFresh checks all three.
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
	err = e.MarkUsed(ctx, worktree)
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
	if !force && e.graphFresh(ctx, worktree, token) {
		return nil
	}
	// A lost count only understates the runs; the index itself goes ahead.
	_ = e.led.Incr(ctx, "lifetime", "graph_index_runs", 1)
	if token == "" {
		if err := e.markBuiltIfFinished(ctx, worktree); err != nil {
			return err
		}
	}
	if err := e.Reconcile(ctx, worktree, src, opts...); err != nil {
		return err
	}
	if token != "" {
		if err := e.st.WriteTx(ctx, func(c store.Conn) error {
			_, err := c.ExecContext(ctx,
				`INSERT INTO meta(key, value) VALUES (?, ?)
				 ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
				graphTokenKey+worktree, token)
			return err
		}); err != nil {
			return err
		}
		// The stamp itself appended a WAL frame after Reconcile's flush; clear it
		// so a completed reconcile leaves the WAL empty (best-effort, like all
		// checkpoints: it yields to concurrent readers).
		_ = e.st.Checkpoint(ctx)
		return nil
	}
	// Outside git no token records that an index finished, and file rows alone
	// may be a cut-short first index; the mark tells a session start this
	// worktree needs no first-index wait.
	return e.writeBuilt(ctx, worktree)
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
	return e.st.WriteTx(ctx, func(c store.Conn) error {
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
