package store

import (
	"context"
	"database/sql"
	_ "embed"
	"fmt"
	"time"
)

// Use the same version for repair verification and PRAGMA user_version.
// The array length is a constant. Tests pin the on-disk contract separately.
const schemaVersion = len(migrations)

// A fixed prefix for a brand new database. Append future migrations as
// usual. They run on top of this schema as well as on existing stores.
const freshVersion = 73

//go:embed schema73.sql
var freshSchema string

// migration is one schema step. sql runs first; run, when set, then runs Go
// code on the same connection, for a step SQL alone cannot express (see
// wipeCodeGraph). Every pending migration runs inside one transaction.
type migration struct {
	sql string
	run func(ctx context.Context, c Conn) error
}

// migrations are applied in order; index+1 becomes user_version.
var migrations = [...]migration{
	// v1: core schema (no FTS yet — FTS5 is added in Phase 1B).
	{sql: `
CREATE TABLE meta (
  key   TEXT PRIMARY KEY,
  value TEXT NOT NULL
);

CREATE TABLE memories (
  id                  TEXT PRIMARY KEY,
  kind                TEXT NOT NULL CHECK (kind IN
                        ('preference','learning','decision','do_not_repeat','bug','action')),
  title               TEXT NOT NULL DEFAULT '',
  body                TEXT NOT NULL DEFAULT '',
  search_text         TEXT NOT NULL DEFAULT '',
  created_at          INTEGER NOT NULL,
  updated_at          INTEGER NOT NULL,
  branch              TEXT,
  worktree            TEXT,
  author              TEXT NOT NULL DEFAULT '',
  source              TEXT NOT NULL DEFAULT '',
  confidence          REAL NOT NULL DEFAULT 1.0,
  reinforcement_count INTEGER NOT NULL DEFAULT 0,
  pinned              INTEGER NOT NULL DEFAULT 0,
  status              TEXT NOT NULL DEFAULT 'active' CHECK (status IN
                        ('active','superseded','archived')),
  superseded_by       TEXT,
  simhash             INTEGER NOT NULL DEFAULT 0,
  extra               TEXT NOT NULL DEFAULT '{}'
);
CREATE INDEX idx_memories_kind   ON memories(kind);
CREATE INDEX idx_memories_status ON memories(status);
CREATE INDEX idx_memories_branch ON memories(branch);

CREATE TABLE memory_refs (
  memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
  ref_type  TEXT NOT NULL CHECK (ref_type IN ('file','symbol','tag')),
  ref_value TEXT NOT NULL,
  PRIMARY KEY (memory_id, ref_type, ref_value)
);
CREATE INDEX idx_memory_refs_lookup ON memory_refs(ref_type, ref_value);

CREATE TABLE memory_minhash (
  memory_id TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
  band      INTEGER NOT NULL,
  hash      INTEGER NOT NULL,
  PRIMARY KEY (memory_id, band)
);
CREATE INDEX idx_memory_minhash_lookup ON memory_minhash(band, hash);

CREATE TABLE counters (
  scope  TEXT NOT NULL,
  metric TEXT NOT NULL,
  value  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (scope, metric)
);

CREATE TABLE sessions (
  id         TEXT PRIMARY KEY,
  agent      TEXT NOT NULL DEFAULT '',
  branch     TEXT,
  worktree   TEXT,
  started_at INTEGER NOT NULL,
  ended_at   INTEGER
);
`},
	// v2: FTS5 full-text index over search_text (Phase 1B). memory_id is
	// UNINDEXED so it is stored and returned but not tokenized. Rows are synced
	// manually from the memory write path — no external-content linkage, because
	// memories.id is a TEXT UUID, not the INTEGER rowid FTS5 external content
	// requires.
	{sql: `
CREATE VIRTUAL TABLE memories_fts USING fts5(
  memory_id UNINDEXED,
  search_text
);
`},
	// v3 (Phase 2): worktree-aware code graph. files is the reconcile diff
	// target; nodes/edges inherit worktree via file_id. nodes_fts is manually
	// synced (FTS5 has no external-content link to TEXT-uuid rowids).
	{sql: `
CREATE TABLE files (
  id              TEXT PRIMARY KEY,
  worktree        TEXT NOT NULL,
  path            TEXT NOT NULL,
  language        TEXT NOT NULL,
  content_hash    TEXT NOT NULL,
  mtime           INTEGER NOT NULL,
  size            INTEGER NOT NULL,
  last_indexed_at INTEGER NOT NULL,
  UNIQUE (worktree, path)
);
CREATE INDEX idx_files_worktree ON files(worktree);

CREATE TABLE nodes (
  id             TEXT PRIMARY KEY,
  file_id        TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  kind           TEXT NOT NULL,
  name           TEXT NOT NULL,
  qualified_name TEXT NOT NULL DEFAULT '',
  signature      TEXT NOT NULL DEFAULT '',
  start_byte     INTEGER NOT NULL,
  end_byte       INTEGER NOT NULL,
  start_line     INTEGER NOT NULL,
  end_line       INTEGER NOT NULL
);
CREATE INDEX idx_nodes_file ON nodes(file_id);
CREATE INDEX idx_nodes_name ON nodes(name);
CREATE INDEX idx_nodes_qname ON nodes(qualified_name);

-- src_node_id is intentionally nullable: a file-scope reference (an import, or
-- a call not nested inside any symbol) has no enclosing definition node.
CREATE TABLE edges (
  id          TEXT PRIMARY KEY,
  src_node_id TEXT REFERENCES nodes(id) ON DELETE CASCADE,
  dst_node_id TEXT REFERENCES nodes(id) ON DELETE SET NULL,
  dst_name    TEXT NOT NULL DEFAULT '',
  kind        TEXT NOT NULL,
  file_id     TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  line        INTEGER NOT NULL
);
CREATE INDEX idx_edges_src ON edges(src_node_id, kind);
CREATE INDEX idx_edges_dst ON edges(dst_node_id);
CREATE INDEX idx_edges_dstname ON edges(dst_name);

CREATE VIRTUAL TABLE nodes_fts USING fts5(
  node_id UNINDEXED,
  name,
  qualified_name
);
`},
	// v4 (Phase 3): compaction/decay signals. last_used_epoch is the activity
	// epoch at which a memory was last recalled (decay = current_epoch - it);
	// recall_count is cumulative recall hits; archived_epoch is when eviction
	// archived the row (drives archive-GC grace). Existing rows backfill to 0 —
	// harmless because eviction is budget-triggered, never age-triggered.
	{sql: `
ALTER TABLE memories ADD COLUMN last_used_epoch INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memories ADD COLUMN recall_count    INTEGER NOT NULL DEFAULT 0;
ALTER TABLE memories ADD COLUMN archived_epoch  INTEGER NOT NULL DEFAULT 0;
CREATE INDEX idx_memories_last_used_epoch ON memories(last_used_epoch);
`},
	// v5 (Phase 2 fix): invalidate the derived code-graph index. The C# parser
	// query was incomplete (missed records/enums/file-scoped namespaces) and the
	// graph FTS did not split camelCase identifiers; both changed in the indexer.
	// The graph (files/nodes/edges/nodes_fts) is fully rebuildable from source, so
	// wipe it and clear the per-worktree freshness token — the next lazy reconcile
	// rebuilds it with the fixed indexer. Memories are untouched. Bump this whenever
	// parser queries or FTS content change so existing caches rebuild on upgrade.
	// Delete children before parents so no foreign-key state is relied upon.
	// Future migrations that need every worktree's graph rebuilt use {run:
	// wipeCodeGraph}, or call it from their own run. FTS5 row deletes write a
	// delete marker per token, so DELETE FROM can grow a long-lived index before
	// rebuilding adds a full copy. Dropping and recreating from the stored
	// definitions leaves the FTS tables as small as on a new store.
	{sql: `
DELETE FROM nodes_fts;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v6 (Phase 2 fix): the TypeScript and JavaScript parser queries were
	// completed to capture enums, type aliases, namespaces, abstract classes, and
	// arrow/function-expression consts (modern TS/React). Same rationale as v5 —
	// the derived graph is rebuildable, so wipe it and clear the freshness token
	// to force a rebuild with the fixed queries. See the v5 comment for the
	// standing convention.
	{sql: `
DELETE FROM nodes_fts;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v7 (Ordia validation fix): the indexer now (a) populates a real dotted
	// qualified_name from the structural context (namespace.class.member, with C#
	// file-scoped namespaces handled) and feeds it to the node FTS, and (b)
	// resolves reference edges within the source file's language FAMILY with a
	// same-file/same-directory preference (so a C# `.Select` no longer binds to a
	// React `Select`). Both change stored node/edge content, so wipe the
	// rebuildable graph and clear the freshness token to force a rebuild with the
	// fixed indexer. See the v5 comment for the standing convention.
	{sql: `
DELETE FROM nodes_fts;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v8 (Tier A search quality): better lexical matching for code symbols, added
	// as BROADENERS so they never dilute an already-precise match. nodes_fts
	// (unicode61) stays the primary exact index; two more are consulted only when
	// the exact pass underfills:
	//   nodes_fts_stem - porter stemming, so an inflected query ("coordinates",
	//                    "bookings") matches the root ("Coordinate", "Booking");
	//   nodes_fts_tri  - trigram over raw name + qualified_name, so a
	//                    mid-identifier substring ("thentica" inside
	//                    "AuthenticationMiddleware") or near-miss is found.
	// The derived graph is rebuildable, so wipe nodes/edges/files + the freshness
	// token to force a reconcile that repopulates all three FTS tables. The
	// broadeners are DROP+CREATEd so the migration is safe to re-run. See the v5
	// comment for the standing convention.
	{sql: `
DROP TABLE IF EXISTS nodes_fts_stem;
CREATE VIRTUAL TABLE nodes_fts_stem USING fts5(
  node_id UNINDEXED,
  name,
  qualified_name,
  tokenize = 'porter unicode61'
);
DROP TABLE IF EXISTS nodes_fts_tri;
CREATE VIRTUAL TABLE nodes_fts_tri USING fts5(
  node_id UNINDEXED,
  content,
  tokenize = 'trigram'
);
DELETE FROM nodes_fts;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v9 (receiver-aware call resolution): add per-scope type bindings and
	// per-edge candidate sets with confidence, plus a receiver column on edges.
	// edges is rebuildable, so it is DROP+CREATEd with the new dst_recv column
	// rather than ALTERed — keeping this migration idempotent, which the rebuild
	// test (TestLatestGraphMigrationRebuildsIndex) requires of the last migration.
	// Wipe the derived graph + freshness token so the new indexer repopulates it.
	// Memories/bugs are untouched (TestV9MigrationPreservesMemories). See the v5
	// comment for the standing convention.
	{sql: `
DROP TABLE IF EXISTS edge_candidates;
DROP TABLE IF EXISTS type_bindings;

DROP TABLE IF EXISTS edges;
CREATE TABLE edges (
  id          TEXT PRIMARY KEY,
  src_node_id TEXT REFERENCES nodes(id) ON DELETE CASCADE,
  dst_node_id TEXT REFERENCES nodes(id) ON DELETE SET NULL,
  dst_name    TEXT NOT NULL DEFAULT '',
  dst_recv    TEXT NOT NULL DEFAULT '',
  kind        TEXT NOT NULL,
  file_id     TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  line        INTEGER NOT NULL
);
CREATE INDEX idx_edges_src     ON edges(src_node_id, kind);
CREATE INDEX idx_edges_dst     ON edges(dst_node_id);
CREATE INDEX idx_edges_dstname ON edges(dst_name);

CREATE TABLE type_bindings (
  id               TEXT PRIMARY KEY,
  file_id          TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  name             TEXT NOT NULL,
  type_name        TEXT NOT NULL,
  scope_start_byte INTEGER NOT NULL,
  scope_end_byte   INTEGER NOT NULL
);
CREATE INDEX idx_type_bindings_file ON type_bindings(file_id);
CREATE INDEX idx_type_bindings_name ON type_bindings(name);

CREATE TABLE edge_candidates (
  edge_id     TEXT NOT NULL REFERENCES edges(id) ON DELETE CASCADE,
  dst_node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  confidence  REAL NOT NULL DEFAULT 0,
  method      TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (edge_id, dst_node_id)
);
CREATE INDEX idx_edge_candidates_dst ON edge_candidates(dst_node_id);

DELETE FROM nodes_fts;
DELETE FROM nodes_fts_stem;
DELETE FROM nodes_fts_tri;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v10 (receiver-aware resolution fix): csharp.scm's member-access call pattern
	// now makes the receiver optional (expression: (_)?), so `this.Method()` calls
	// — which parse without an `expression` field — are captured again (Phase 1's
	// required-expression pattern silently dropped them). Indexer change, so wipe
	// the rebuildable graph + freshness token to force a rebuild. Memories/bugs
	// untouched. See the v5 comment for the standing convention.
	{sql: `
DELETE FROM edge_candidates;
DELETE FROM type_bindings;
DELETE FROM nodes_fts;
DELETE FROM nodes_fts_stem;
DELETE FROM nodes_fts_tri;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v11 (receiver-aware resolution, Phase 3): the resolver now scores S5
	// name-only candidates by AMBIGUITY (unique match = medium/expandable, several
	// = low/terminal) — a change to the stored edge_candidates confidences that the
	// freshness token (gated on source state) would not otherwise pick up. Wipe the
	// rebuildable graph + freshness token so the next reconcile re-resolves with
	// the new confidence model. Memories/bugs untouched. See the v5 comment.
	{sql: `
DELETE FROM edge_candidates;
DELETE FROM type_bindings;
DELETE FROM nodes_fts;
DELETE FROM nodes_fts_stem;
DELETE FROM nodes_fts_tri;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v12 (todo kind): widen the memories CHECK constraints to admit kind='todo'
	// and status='done'. SQLite cannot ALTER a CHECK, and a table rebuild is unsafe
	// here (migrations run inside one BEGIN IMMEDIATE, so PRAGMA foreign_keys=OFF is
	// a no-op, and dropping memories would cascade-delete memory_refs/memory_minhash).
	// Instead edit the stored schema text via writable_schema, swapping ONLY the two
	// CHECK value-lists with replace() — this preserves columns appended by earlier
	// ALTER migrations. A bare UPDATE of sqlite_master does not invalidate other
	// connections' cached schema parse, so we finish with writable_schema=RESET, which
	// reloads the schema and bumps the cookie so every pooled connection reparses the
	// widened CHECKs. The `sql NOT LIKE` guards keep the edit idempotent (safe to
	// re-run). This is NOT a graph migration; the derived graph is left untouched.
	{sql: `
PRAGMA writable_schema=ON;
UPDATE sqlite_master
   SET sql = replace(sql,
     '''preference'',''learning'',''decision'',''do_not_repeat'',''bug'',''action''',
     '''preference'',''learning'',''decision'',''do_not_repeat'',''bug'',''action'',''todo''')
 WHERE type='table' AND name='memories' AND sql NOT LIKE '%''todo''%';
UPDATE sqlite_master
   SET sql = replace(sql,
     '''active'',''superseded'',''archived''',
     '''active'',''superseded'',''archived'',''done''')
 WHERE type='table' AND name='memories' AND sql NOT LIKE '%''done''%';
PRAGMA writable_schema=RESET;
`},
	// v13 (index edges by file_id): the per-file rewrite path deletes a file's
	// edges by file_id on every re-index (`DELETE FROM edges WHERE file_id=?`), and
	// the resolver joins/filters edges by file_id; both were full table scans of
	// edges. Add the covering index. Purely additive — the derived graph is left
	// intact (no wipe), so existing stores gain the index without a rebuild.
	{sql: `
CREATE INDEX IF NOT EXISTS idx_edges_file ON edges(file_id);
`},
	// v14 (indexable receiver match): the call resolver's typed/static strategies
	// matched a method to its declaring type with `qualified_name LIKE '%.T.name'`,
	// a leading-wildcard scan run per same-name node — quadratic on large C# repos
	// (S2 alone hit ~4 min on HotChocolate). nodes.parent_name stores a symbol's
	// immediate enclosing scope (the second-to-last qualified_name segment) so the
	// match becomes an indexed equality pre-filter `m.parent_name = lastseg(T)`.
	// Indexer change (new stored column), so wipe the rebuildable graph + freshness
	// token to force a rebuild that populates it. See the v5 comment for the
	// standing convention.
	//
	// The graph is wiped here anyway, so rather than a non-re-runnable
	// `ALTER TABLE ... ADD COLUMN`, the nodes table is dropped and recreated WITH the
	// new column — making the whole migration idempotent (safe to replay, which the
	// migration tests exercise by rolling user_version back). Children referencing
	// nodes are emptied first so the DROP has no rows to violate; edges' foreign key
	// re-binds to the recreated table by name.
	{sql: `
DELETE FROM nodes_fts;
DELETE FROM nodes_fts_stem;
DELETE FROM nodes_fts_tri;
DELETE FROM edge_candidates;
DELETE FROM type_bindings;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';

DROP TABLE nodes;
CREATE TABLE nodes (
  id             TEXT PRIMARY KEY,
  file_id        TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
  kind           TEXT NOT NULL,
  name           TEXT NOT NULL,
  qualified_name TEXT NOT NULL DEFAULT '',
  parent_name    TEXT NOT NULL DEFAULT '',
  signature      TEXT NOT NULL DEFAULT '',
  start_byte     INTEGER NOT NULL,
  end_byte       INTEGER NOT NULL,
  start_line     INTEGER NOT NULL,
  end_line       INTEGER NOT NULL
);
CREATE INDEX idx_nodes_file        ON nodes(file_id);
CREATE INDEX idx_nodes_name        ON nodes(name);
CREATE INDEX idx_nodes_qname       ON nodes(qualified_name);
CREATE INDEX idx_nodes_name_parent ON nodes(name, parent_name);

-- Composite seek for the typed-receiver strategy's binding lookup
-- (tb.file_id = ? AND tb.name = ?): with only the single-column file_id index the
-- name was a residual scan, and at large scale the planner abandoned the good plan
-- and built a transient index instead (S2 spiked from ~2s to >3min on HotChocolate).
CREATE INDEX IF NOT EXISTS idx_type_bindings_file_name ON type_bindings(file_id, name);
`},
	// v15: graph cache reset so the now-populated node `signature` column
	// backfills on the next reconcile. Clears all graph-derived rows + freshness
	// tokens; memories are untouched. ReconcileIfStale re-indexes every file.
	{sql: `
DELETE FROM nodes_fts;
DELETE FROM nodes_fts_stem;
DELETE FROM nodes_fts_tri;
DELETE FROM edge_candidates;
DELETE FROM type_bindings;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v16: graph cache reset so the new `annotates` edges (attribute/decorator
	// usages) backfill on the next reconcile. Same scope as v15 — graph-derived
	// rows + freshness tokens only; memories are untouched.
	{sql: `
DELETE FROM nodes_fts;
DELETE FROM nodes_fts_stem;
DELETE FROM nodes_fts_tri;
DELETE FROM edge_candidates;
DELETE FROM type_bindings;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v17 (feedback kind): widen the memories CHECK constraints to admit
	// kind='feedback' (recorded only via report_recarto_issue, into the dedicated
	// global feedback store) and status='resolved' (the feedback triage terminal).
	// Same mechanism and rationale as v12's todo widening: SQLite cannot ALTER a
	// CHECK and a table rebuild is unsafe inside the migration transaction, so edit
	// the stored schema text via writable_schema, swapping ONLY the two CHECK
	// value-lists with replace() to preserve ALTER-appended columns, then RESET so
	// pooled connections reparse. The `sql NOT LIKE` guards keep it idempotent. This
	// is NOT a graph migration; the derived graph is left untouched.
	{sql: `
PRAGMA writable_schema=ON;
UPDATE sqlite_master
   SET sql = replace(sql,
     '''preference'',''learning'',''decision'',''do_not_repeat'',''bug'',''action'',''todo''',
     '''preference'',''learning'',''decision'',''do_not_repeat'',''bug'',''action'',''todo'',''feedback''')
 WHERE type='table' AND name='memories' AND sql NOT LIKE '%''feedback''%';
UPDATE sqlite_master
   SET sql = replace(sql,
     '''active'',''superseded'',''archived'',''done''',
     '''active'',''superseded'',''archived'',''done'',''resolved''')
 WHERE type='table' AND name='memories' AND sql NOT LIKE '%''resolved''%';
PRAGMA writable_schema=RESET;
`},
	// v18: the Go parser now records single-spec type declarations with the
	// `type` keyword span (start_byte/start_line now cover the leading `type`
	// keyword, not just the identifier). Spans are stored at index time, so
	// existing caches contain the old, narrower spans and will not be updated
	// by the freshness-token reconcile alone. Wipe the rebuildable derived
	// graph + freshness tokens to force a full reindex with the corrected
	// parser. Memories are untouched. See the v5 comment for the standing
	// convention.
	{sql: `
DELETE FROM nodes_fts;
DELETE FROM nodes_fts_stem;
DELETE FROM nodes_fts_tri;
DELETE FROM edge_candidates;
DELETE FROM type_bindings;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v19: graph_deltas journals symbol-level index changes (added/removed/changed
	// per file) so a session can show "what changed since you were last here"
	// without snapshots or re-parsing. Rows are written by writeFileGraph/deleteFile
	// at reindex time and pruned by session age; the table starts empty and is NOT
	// derived state worth wiping elsewhere. Memories are untouched. See the v5
	// comment for the standing convention.
	// CREATE TABLE … IF NOT EXISTS keeps this migration idempotent when the store
	// is rolled back (user_version reset) and reopened (e.g. in migration tests).
	{sql: `
CREATE TABLE IF NOT EXISTS graph_deltas (
  id             TEXT PRIMARY KEY,
  worktree       TEXT NOT NULL,
  path           TEXT NOT NULL,
  qualified_name TEXT NOT NULL,
  kind           TEXT NOT NULL,
  change         TEXT NOT NULL CHECK (change IN ('added','removed','changed')),
  at             INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_graph_deltas_wt_at ON graph_deltas(worktree, at);
`},
	// v20 (HTTP memory sync): two additive, non-graph tables supporting
	// cross-machine memory sync over the HTTP API (internal/remotesync,
	// internal/syncserver).
	//
	// memory_tombstones records explicit Forget()s so a hard delete can be
	// propagated to remote peers (a bare DELETE leaves nothing to sync) and so an
	// incoming non-deleted record older than a recorded delete does not
	// resurrect it. `pushed` distinguishes a tombstone this machine authored and
	// must still push (0) from one it learned about from a remote pull, which
	// must never be pushed back (1) — see memory.SyncApply.
	//
	// memory_sync_outbox is the local push queue: a row is present exactly when
	// that memory has a LOCALLY authored change (Record/ImportMemory/dedup
	// merge) not yet confirmed pushed. It is populated only by local-authoring
	// paths and cleared after a successful push, NEVER touched by SyncApply's
	// own pull-merge writes — this is what makes push selection immune to
	// clock skew and to echoing a just-pulled remote row back at the server
	// (a naive `updated_at > watermark` selector could not tell the two apart).
	// ON DELETE CASCADE keeps it tidy when a memory is later hard-deleted.
	// Both tables start empty and are idempotent (IF NOT EXISTS) so the
	// migration replays safely under the rollback tests.
	{sql: `
CREATE TABLE IF NOT EXISTS memory_tombstones (
  id         TEXT PRIMARY KEY,
  deleted_at INTEGER NOT NULL,
  pushed     INTEGER NOT NULL DEFAULT 0
);

CREATE TABLE IF NOT EXISTS memory_sync_outbox (
  memory_id  TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
  updated_at INTEGER NOT NULL
);
`},
	// v21 (HTTP memory sync): idempotency guard for the near-duplicate
	// reinforce-merge path in memory.SyncApply.
	//
	// When an incoming wire record's id has no local row but content-matches an
	// existing row via MinHash (independent authoring converging — e.g. the same
	// learning recorded on two machines under two different ids), SyncApply
	// reinforces the existing row rather than creating a new one at the incoming
	// id. That incoming id therefore never becomes a row of its own, so without
	// remembering it was already merged, EVERY re-application of the identical
	// wire record (a client retry after a push whose response was lost, or a
	// replayed pull page) would reinforce the target again and — on the server —
	// bump sync_index.seq again, violating "an idempotent re-application must be
	// a Noop". memory_sync_merges(id) records the canonical row an incoming id
	// was last merged into and at what updated_at, so a later apply of the same
	// (id, updated_at) is recognized as already-applied and returns Noop.
	// Idempotent (IF NOT EXISTS) so the migration replays safely.
	{sql: `
CREATE TABLE IF NOT EXISTS memory_sync_merges (
  id            TEXT PRIMARY KEY,
  canonical_id  TEXT NOT NULL,
  updated_at    INTEGER NOT NULL
);
`},
	// v22 (semantic memory recall): model vectors and the FTS5 vocabulary view
	// are derived state. Vectors are neither synced nor exported and are lazily
	// re-embedded after repair; the vocabulary is recreated from the FTS index.
	{sql: `
CREATE TABLE IF NOT EXISTS memory_vectors (
  memory_id TEXT PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
  model     TEXT NOT NULL,
  source_at INTEGER NOT NULL,
  vec       BLOB NOT NULL
);
CREATE VIRTUAL TABLE IF NOT EXISTS memories_fts_vocab USING fts5vocab(memories_fts, 'row');
`},
	// v23 (Rust support): .rs files are now indexed. Existing worktrees already
	// hold them on disk, but the git-state freshness token does not change on a
	// binary upgrade, so ReconcileIfStale would never look. Clearing the tokens
	// forces one reconcile, which indexes the never-seen .rs files and skips every
	// unchanged file by mtime/size. No wipe: no existing language's output changed.
	{sql: `
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v24 (Python support): the same token reset as v23, so the next reconcile
	// indexes the .py files already on disk.
	{sql: `
DELETE FROM meta WHERE key LIKE 'graph_token:%';
`},
	// v25: map node ids to FTS rowids so per-file FTS cleanup can seek by rowid
	// instead of scanning every symbol in every worktree.
	{sql: `
CREATE TABLE IF NOT EXISTS node_fts_rows (
  fts_rowid INTEGER PRIMARY KEY,
  node_id   TEXT NOT NULL UNIQUE REFERENCES nodes(id) ON DELETE CASCADE
);
INSERT OR IGNORE INTO node_fts_rows(fts_rowid, node_id)
SELECT rowid, node_id FROM nodes_fts
WHERE node_id IN (SELECT id FROM nodes);
`},
	// v26: name lookups that filter by kind (the name-fallback and implicit-ctor
	// strategies) test it in the index instead of fetching every same-name node.
	{sql: `
DROP INDEX IF EXISTS idx_nodes_name;
CREATE INDEX idx_nodes_name ON nodes(name, kind);
`},
	// v27: the implicit-ctor strategy no longer binds C# member calls
	// (list.Add(x) is never class Add; see graph.ctorCallSite). Drop the stale
	// candidates; ctor only fires for otherwise-unresolved calls, so those edges
	// become unresolved, exactly as a fresh resolve leaves them.
	{sql: `
CREATE TEMP TABLE _v27 AS
  SELECT DISTINCT ec.edge_id FROM edge_candidates ec
    JOIN edges e ON e.id = ec.edge_id
    JOIN files f ON f.id = e.file_id
   WHERE ec.method = 'ctor' AND f.language = 'csharp' AND e.dst_recv <> '';
DELETE FROM edge_candidates WHERE method = 'ctor' AND edge_id IN (SELECT edge_id FROM _v27);
UPDATE edges SET dst_node_id = NULL WHERE id IN (SELECT edge_id FROM _v27);
DROP TABLE _v27;
`},
	// v28: graph_deltas.seen_at is when the index saw the version a row's change
	// comes from. A change credited to an earlier edit moves its file's
	// later-counting rows back to just before then, so they fold before the edit
	// (see graph.insertDeltas). Rows written before stay NULL.
	{run: func(ctx context.Context, c Conn) error {
		var n int
		if err := c.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM pragma_table_info('graph_deltas') WHERE name = 'seen_at'`).Scan(&n); err != nil || n > 0 {
			return err
		}
		_, err := c.ExecContext(ctx, `ALTER TABLE graph_deltas ADD COLUMN seen_at INTEGER`)
		return err
	}},
	// v29: seq orders journal writes (the counter is meta graph_delta_seq);
	// delta_mark is a journal seq every row up to which a full block of the
	// session had in its range, or a lower one (see graph.ChangeRange). Existing
	// rows stay NULL: an older binary's rows are never late, and its sessions add
	// no late part.
	{run: func(ctx context.Context, c Conn) error {
		for _, col := range []struct{ table, name string }{
			{"graph_deltas", "seq"},
			{"sessions", "delta_mark"},
		} {
			var n int
			if err := c.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM pragma_table_info('`+col.table+`') WHERE name = ?`, col.name).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			if _, err := c.ExecContext(ctx,
				`ALTER TABLE `+col.table+` ADD COLUMN `+col.name+` INTEGER`); err != nil {
				return err
			}
		}
		return nil
	}},
	// v30: per-session memory feedback votes and derived aggregate/dispute state.
	{sql: `
CREATE TABLE IF NOT EXISTS memory_votes (
  memory_id  TEXT NOT NULL REFERENCES memories(id) ON DELETE CASCADE,
  session_id TEXT NOT NULL,
  verdict    TEXT NOT NULL CHECK (verdict IN ('verified','noisy','outdated','incorrect')),
  reason     TEXT NOT NULL DEFAULT '',
  at         INTEGER NOT NULL,
  PRIMARY KEY (memory_id, session_id)
);
`, run: func(ctx context.Context, c Conn) error {
		for _, col := range []struct{ name, def string }{
			{"supersedes_id", "TEXT NOT NULL DEFAULT ''"},
			{"upvote_count", "INTEGER NOT NULL DEFAULT 0"},
			{"noise_count", "INTEGER NOT NULL DEFAULT 0"},
			{"downvote_count", "INTEGER NOT NULL DEFAULT 0"},
			{"last_verified_at", "INTEGER NOT NULL DEFAULT 0"},
			{"disputed_at", "INTEGER NOT NULL DEFAULT 0"},
			{"dispute_reason", "TEXT NOT NULL DEFAULT ''"},
			{"active_dispute_count", "INTEGER NOT NULL DEFAULT 0"},
			{"dispute_archived", "INTEGER NOT NULL DEFAULT 0"},
		} {
			var n int
			if err := c.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM pragma_table_info('memories') WHERE name = ?`, col.name).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			if _, err := c.ExecContext(ctx,
				`ALTER TABLE memories ADD COLUMN `+col.name+` `+col.def); err != nil {
				return err
			}
		}
		return nil
	}},
	// v31: symbol body hashes and anchor hashes for code-drift detection; wipe
	// the rebuildable code graph so existing worktrees repopulate body_hash and
	// anchor_hash on next index while precious tables remain untouched.
	{run: func(ctx context.Context, c Conn) error {
		for _, col := range []struct{ table, name, def string }{
			{"nodes", "body_hash", "TEXT NOT NULL DEFAULT ''"},
			{"files", "anchor_hash", "TEXT NOT NULL DEFAULT ''"},
			{"memory_refs", "anchor_hash", "TEXT NOT NULL DEFAULT ''"},
		} {
			var n int
			if err := c.QueryRowContext(ctx,
				`SELECT COUNT(*) FROM pragma_table_info('`+col.table+`') WHERE name = ?`, col.name).Scan(&n); err != nil {
				return err
			}
			if n > 0 {
				continue
			}
			if _, err := c.ExecContext(ctx,
				`ALTER TABLE `+col.table+` ADD COLUMN `+col.name+` `+col.def); err != nil {
				return err
			}
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v32: client pending delivery outbox and server idempotency ledger for
	// one-way Recarto issue reports. Additive only; code graph is untouched.
	{sql: `
CREATE TABLE IF NOT EXISTS issue_delivery_outbox (
  occurrence_id TEXT PRIMARY KEY,
  destination   TEXT NOT NULL,
  payload       TEXT NOT NULL,
  created_at    INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_issue_delivery_dest
  ON issue_delivery_outbox(destination, created_at, occurrence_id);

CREATE TABLE IF NOT EXISTS issue_occurrences (
  occurrence_id TEXT PRIMARY KEY,
  issue_id      TEXT NOT NULL,
  received_at   INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_issue_occurrences_issue
  ON issue_occurrences(issue_id);
`},
	// v33: preserve reference syntax, method dispatch and the
	// visibility of local functions at each call's byte offset.
	// Rebuild derived data once: existing languages have new extraction rules
	// and a worktree's freshness token cannot see newly supported languages.
	{run: func(ctx context.Context, c Conn) error {
		const intFlag = "INTEGER NOT NULL DEFAULT 0"
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"nodes", "dispatch", "TEXT NOT NULL DEFAULT ''"},
			{"nodes", "local_start_byte", intFlag}, {"nodes", "local_end_byte", intFlag},
			{"edges", "syntax", "TEXT NOT NULL DEFAULT ''"}, {"edges", "start_byte", intFlag},
		}); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `CREATE INDEX IF NOT EXISTS idx_nodes_local
			ON nodes(file_id, name) WHERE local_end_byte > 0`); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v34: keep the target index sparse. The composite binding index
	// also handles by-file deletes. Keep each candidate in a single tree.
	{sql: `
DROP INDEX IF EXISTS idx_edges_dst;
CREATE INDEX idx_edges_dst ON edges(dst_node_id) WHERE dst_node_id IS NOT NULL;
DROP INDEX IF EXISTS idx_type_bindings_file;
DROP INDEX IF EXISTS idx_type_bindings_name;
CREATE INDEX IF NOT EXISTS idx_nodes_dotted ON nodes(qualified_name) WHERE instr(name,'.') > 0;
CREATE TABLE candidates_v34 (
  edge_id     TEXT NOT NULL REFERENCES edges(id) ON DELETE CASCADE,
  dst_node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
  confidence  REAL NOT NULL DEFAULT 0,
  method      TEXT NOT NULL DEFAULT '',
  PRIMARY KEY (edge_id, dst_node_id)
) WITHOUT ROWID;
INSERT INTO candidates_v34 SELECT edge_id, dst_node_id, confidence, method FROM edge_candidates;
DROP TABLE edge_candidates;
ALTER TABLE candidates_v34 RENAME TO edge_candidates;
CREATE INDEX idx_edge_candidates_dst ON edge_candidates(dst_node_id);
`},
	// v35: the stemmed index also covers declaration, path and doc words.
	// Older rows cannot recover documentation without reading source.
	// Rebuild the derived graph once, retaining the memory and edit history.
	{sql: `
DROP TABLE IF EXISTS nodes_fts_stem;
CREATE VIRTUAL TABLE nodes_fts_stem USING fts5(
  node_id UNINDEXED, name, qualified_name, declaration, location, documentation,
  tokenize = 'porter unicode61'
);
`, run: wipeCodeGraph},
	// v36: multiple processes can edit a memory in the same millisecond.
	// Invalidate derived vectors by content, and provide a revision for
	// readers that retain a snapshot. Recall counters do not affect it.
	{sql: `
DELETE FROM memory_vectors;
CREATE TABLE IF NOT EXISTS memory_vector_state (
  id       INTEGER PRIMARY KEY CHECK (id = 1),
  revision INTEGER NOT NULL
);
INSERT OR IGNORE INTO memory_vector_state(id, revision) VALUES (1, 0);
CREATE TRIGGER IF NOT EXISTS memory_vector_insert AFTER INSERT ON memories BEGIN
  UPDATE memory_vector_state SET revision=revision+1;
END;
CREATE TRIGGER IF NOT EXISTS memory_vector_delete AFTER DELETE ON memories BEGIN
  UPDATE memory_vector_state SET revision=revision+1;
END;
CREATE TRIGGER IF NOT EXISTS memory_vector_update
AFTER UPDATE OF id, title, body, updated_at, kind, status ON memories BEGIN
  DELETE FROM memory_vectors WHERE memory_id=OLD.id
    AND (OLD.title IS NOT NEW.title OR OLD.body IS NOT NEW.body);
  UPDATE memory_vector_state SET revision=revision+1;
END;
`},
	// v37: only notes shortlisted for contextual reranking need a
	// second vector. Share the static vector's lifetime and edit guards.
	{run: func(ctx context.Context, c Conn) error {
		return ensureColumns(ctx, c, []migrationColumn{
			{"memory_vectors", "context_model", "TEXT"},
			{"memory_vectors", "context_vec", "BLOB"},
		})
	}},
	// v38: diagnosis is part of a bug's lexical and semantic document.
	{sql: `
CREATE TRIGGER IF NOT EXISTS memory_vector_bug AFTER UPDATE OF extra,kind ON memories
WHEN CASE WHEN OLD.kind='bug' THEN OLD.extra ELSE '{}' END
  IS NOT CASE WHEN NEW.kind='bug' THEN NEW.extra ELSE '{}' END
BEGIN
  DELETE FROM memory_vectors WHERE memory_id=OLD.id;
  UPDATE memory_vector_state SET revision=revision+1;
END;
`, run: migrateBugSearch},
	// v39: record tests embedded in source files. Rebuild the derived
	// graph for new Rust syntax, documentation terms and call locations.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"nodes", "is_test", "INTEGER NOT NULL DEFAULT 0"},
		}); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v40: a rooted type or static receiver must match the full
	// namespace. Reparse to distinguish global:: and assembly aliases.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"edges", "rooted", "INTEGER NOT NULL DEFAULT 0"},
			{"type_bindings", "rooted", "INTEGER NOT NULL DEFAULT 0"},
		}); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v41: match C# overloads by the accepted argument range.
	// Negative parameter or argument counts mean unknown.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"nodes", "min_args", "INTEGER NOT NULL DEFAULT 0"},
			{"nodes", "param_count", "INTEGER NOT NULL DEFAULT -1"},
			{"nodes", "variadic", "INTEGER NOT NULL DEFAULT 0"},
			{"edges", "arg_count", "INTEGER NOT NULL DEFAULT -1"},
		}); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v42: keep the declared types used for C# argument inference.
	// Argument edges and their enclosing calls always share a file.
	{sql: `
CREATE TABLE IF NOT EXISTS call_arguments (
    edge_id TEXT PRIMARY KEY REFERENCES edges(id) ON DELETE CASCADE,
    parent_id TEXT NOT NULL REFERENCES edges(id) ON DELETE CASCADE,
    position INTEGER NOT NULL,
    name TEXT NOT NULL,
    elements INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_call_arguments_parent ON call_arguments(parent_id);
`, run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"nodes", "parameters", "TEXT NOT NULL DEFAULT ''"},
		}); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v43: record private methods for C# name-only call filtering.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"nodes", "is_private", "INTEGER NOT NULL DEFAULT 0"},
		}); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v44: store the declaring type of fields and properties. Keep
	// chained receiver lookups sparse and tied to their call sites.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"type_bindings", "member_owner", "TEXT NOT NULL DEFAULT ''"},
		}); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `
CREATE TABLE IF NOT EXISTS member_receivers(
    edge_id TEXT PRIMARY KEY REFERENCES edges(id) ON DELETE CASCADE,
    receiver TEXT NOT NULL,
    member TEXT NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_receiver_member ON member_receivers(member);
CREATE INDEX IF NOT EXISTS idx_member_types ON type_bindings(name,member_owner) WHERE member_owner<>'';
`); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v45: retain C# factory result types and their dependent receivers.
	{sql: `
CREATE TABLE IF NOT EXISTS call_results (
    edge_id TEXT PRIMARY KEY REFERENCES edges(id) ON DELETE CASCADE,
    producer_id TEXT NOT NULL REFERENCES edges(id) ON DELETE CASCADE,
    type_name TEXT NOT NULL DEFAULT '',
    rooted INTEGER NOT NULL DEFAULT 0,
    awaited INTEGER NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_results_producer ON call_results(producer_id);
CREATE INDEX IF NOT EXISTS idx_results_type ON call_results(type_name) WHERE type_name<>'';
`, run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"nodes", "result_type", "TEXT NOT NULL DEFAULT ''"},
			{"nodes", "awaited_type", "TEXT NOT NULL DEFAULT ''"},
		}); err != nil {
			return err
		}
		return wipeCodeGraph(ctx, c)
	}},
	// v46: plural acronyms changed the tokenizer. Keep the existing
	// graph usable while each worktree refreshes its search documents.
	// Retain a nonempty token for a previously completed Git index.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"files", "refresh_terms", "INTEGER NOT NULL DEFAULT 0"},
		}); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `
UPDATE files SET refresh_terms=1;
UPDATE meta SET value='v45:' || value WHERE key GLOB 'graph_token:*' AND value<>'';`)
		return err
	}},
	// v47: reuse the document refresh to annotate existing operations.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"nodes", "body_form", "INTEGER NOT NULL DEFAULT 0"},
		}); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `
UPDATE files SET refresh_terms=1 WHERE id IN (SELECT file_id FROM nodes WHERE kind IN ('function','method','constructor'));
UPDATE meta SET value='v46:' || value WHERE key GLOB 'graph_token:*' AND value<>'';`)
		return err
	}},
	// v48: syntax changes need a real parse, including references in
	// files whose declarations are unchanged. Keep existing graphs
	// usable until their individual worktrees are refreshed.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"files", "reparse", "INTEGER NOT NULL DEFAULT 0"},
		}); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `
UPDATE files SET reparse=1 WHERE language IN ('javascript','typescript','tsx','vue','svelte','graphql');
UPDATE meta SET value='v47:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE reparse=1
);`)
		return err
	}},
	// v49: a contentless file index supplies candidates for source searches.
	// Backfill on reconcile. Unchanged files need no parse or graph rewrite.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"files", "source_rowid", "INTEGER"},
		}); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `
CREATE VIRTUAL TABLE IF NOT EXISTS source_fts USING fts5(
    tags, content='', contentless_delete=1, detail='none', tokenize='ascii'
);
-- Each batch of source fingerprints adds many distinct terms. Merge
-- less often during bulk loads to avoid rewriting the same postings.
INSERT INTO source_fts(source_fts,rank) VALUES('automerge',12);
CREATE UNIQUE INDEX IF NOT EXISTS idx_files_source ON files(source_rowid);
CREATE TRIGGER IF NOT EXISTS files_source_delete AFTER DELETE ON files
WHEN old.source_rowid IS NOT NULL BEGIN
    DELETE FROM source_fts WHERE rowid=old.source_rowid;
END;
CREATE TRIGGER IF NOT EXISTS files_source_replace AFTER UPDATE OF source_rowid ON files
WHEN old.source_rowid IS NOT NULL AND old.source_rowid IS NOT new.source_rowid BEGIN
    DELETE FROM source_fts WHERE rowid=old.source_rowid;
END;
UPDATE meta SET value='v48:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE source_rowid IS NULL
);`)
		return err
	}},
	// v50: a compact search document for each production declaration.
	// Keep invalidation in SQLite so an older writer cannot leave a
	// document pointing at a reused FTS row. A null recipe queues a file
	// for reconstruction from indexed, filtered fields on reconciliation.
	{sql: `
CREATE TABLE IF NOT EXISTS semantic_files (
    worktree TEXT NOT NULL,
    path TEXT NOT NULL,
    language TEXT NOT NULL,
    recipe TEXT,
    documents BLOB,
    PRIMARY KEY (worktree, path),
    FOREIGN KEY (worktree, path) REFERENCES files(worktree, path)
        ON DELETE CASCADE ON UPDATE CASCADE
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_semantic_pending
    ON semantic_files(worktree, path) WHERE recipe IS NULL;
INSERT OR IGNORE INTO semantic_files(worktree, path, language)
    SELECT worktree, path, language FROM files;
CREATE TRIGGER IF NOT EXISTS semantic_file_insert AFTER INSERT ON files BEGIN
    INSERT INTO semantic_files(worktree, path, language)
        VALUES(new.worktree, new.path, new.language);
END;
CREATE TRIGGER IF NOT EXISTS semantic_file_update
    AFTER UPDATE OF content_hash, source_rowid, language, path ON files BEGIN
    UPDATE semantic_files SET language=new.language, recipe=NULL, documents=NULL
        WHERE worktree=new.worktree AND path=new.path;
END;
`},
	// v51: a loop-closing macro can hide later C or C++ definitions.
	// Keep the existing graph until the worktree is available. The
	// refresh screens for the old parse error before rewriting a file.
	{sql: `
UPDATE files SET reparse=2 WHERE language IN ('c','cpp') AND reparse=0;
UPDATE meta SET value='v50:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE reparse=2
);`},
	// v52: numbered terms in identifiers, comments and source postings.
	// Keep any pending full refresh. Reconciliation checks the original
	// bytes before refreshing derived data, including for unchanged files.
	{sql: `
UPDATE files SET refresh_terms=2 WHERE refresh_terms=0;
UPDATE meta SET value='v51:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE refresh_terms=2
);`},
	// v53: a Rust tests.rs module also contains unannotated helpers.
	// Mark helpers in place. Reset only these files' source postings:
	// the update trigger clears their semantic documents and reindexing
	// restores literal search without production word matches.
	{sql: `
UPDATE nodes SET is_test=1 WHERE file_id IN (
    SELECT id FROM files WHERE language='rust'
      AND (lower(path)='tests.rs' OR lower(path) GLOB '*/tests.rs')
) AND is_test=0;
UPDATE files SET source_rowid=NULL WHERE language='rust'
  AND (lower(path)='tests.rs' OR lower(path) GLOB '*/tests.rs');
UPDATE meta SET value='v52:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='rust' AND source_rowid IS NULL
      AND (lower(path)='tests.rs' OR lower(path) GLOB '*/tests.rs')
);`},
	// v54: imports and exports are separate from lexical call names.
	// Keep every possible file match, even a file with no exports, so
	// an ambiguous path cannot silently choose one implementation.
	// Preserve earlier requests to reparse the same file.
	{sql: `
CREATE TABLE IF NOT EXISTS module_paths(
    file_id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    specifier TEXT NOT NULL,
    PRIMARY KEY (file_id, specifier)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_module_specifier ON module_paths(specifier);
CREATE TABLE IF NOT EXISTS module_exports(
    file_id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    node_id TEXT NOT NULL REFERENCES nodes(id) ON DELETE CASCADE,
    PRIMARY KEY (file_id, name)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_module_export_node ON module_exports(node_id);
CREATE TABLE IF NOT EXISTS module_calls(
    edge_id TEXT PRIMARY KEY REFERENCES edges(id) ON DELETE CASCADE,
    specifier TEXT NOT NULL,
    name TEXT NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_module_call_specifier ON module_calls(specifier);
UPDATE files SET reparse=3 WHERE language IN ('javascript','typescript','tsx') AND reparse=0;
UPDATE meta SET value='v53:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE reparse=3
);`},
	// v55: a Python package can define an attribute that takes precedence
	// over a submodule. Track this dependency for receiver calls made
	// through a from-import. Reuse the call-only backfill introduced in v54.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"module_calls", "package_key", "TEXT NOT NULL DEFAULT ''"},
			{"module_exports", "uncertain", "INTEGER NOT NULL DEFAULT 0"},
		}); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `
CREATE INDEX IF NOT EXISTS idx_module_call_package ON module_calls(package_key) WHERE package_key<>'';
CREATE TABLE IF NOT EXISTS module_members(
    file_id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    PRIMARY KEY (file_id, name)
) WITHOUT ROWID;
UPDATE files SET reparse=3 WHERE language='python' AND reparse=0;
UPDATE meta SET value='v54:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='python' AND reparse=3
);`)
		return err
	}},
	// v56: unqualified calls to package functions use the existing
	// module tables. Refresh the bindings without rewriting search terms.
	{sql: `
UPDATE files SET reparse=3 WHERE language='go' AND reparse=0;
UPDATE meta SET value='v55:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='go' AND reparse=3
);`},
	// v57: earlier Go grammars can lose complete declarations after
	// new(value). A pending module pass also checks for this damage.
	{sql: `
CREATE INDEX IF NOT EXISTS idx_module_member_name ON module_members(name);
UPDATE files SET reparse=4 WHERE language='go' AND reparse=0;
UPDATE meta SET value='v56:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='go' AND reparse=4
);`},
	// v58: recover the receiver syntax of Rust impl blocks. No new
	// search documents, graph edges or journal entries are required.
	{sql: `
UPDATE files SET reparse=5 WHERE language='rust' AND reparse=0
    AND id IN (SELECT file_id FROM nodes WHERE kind='impl');
UPDATE meta SET value='v57:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='rust' AND reparse=5
);`},
	// v59: a C++ template can disambiguate a .h file despite errors
	// elsewhere. The next index checks C headers and rewrites only
	// those that change language. Keep earlier refresh work intact.
	{sql: `
UPDATE files SET reparse=6 WHERE language='c' AND path GLOB '*.h' AND reparse=0;
UPDATE meta SET value='v58:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE reparse=6
);`},
	// v60: record explicit relative ES module re-exports. The source of
	// the forwarding file determines these keys. A changing destination
	// must be resolved again without rewriting its importers.
	{sql: `
CREATE TABLE IF NOT EXISTS module_reexports(
    file_id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    specifier TEXT NOT NULL,
    target TEXT NOT NULL,
    PRIMARY KEY (file_id, name)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_module_reexport_source ON module_reexports(specifier);
UPDATE files SET reparse=7 WHERE language IN ('javascript','typescript','tsx') AND reparse=0;
UPDATE meta SET value='v59:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE reparse=7
);`},
	// v61: distinguish the package declaring a Go method and the
	// qualifier of an imported receiver type. A Go graph refresh
	// includes the package and syntax passes requested in v56–57.
	{run: func(ctx context.Context, c Conn) error {
		if err := ensureColumns(ctx, c, []migrationColumn{
			{"files", "go_package", "TEXT NOT NULL DEFAULT ''"},
			{"call_results", "result_index", "INTEGER NOT NULL DEFAULT 0"},
			{"call_results", "result_count", "INTEGER NOT NULL DEFAULT 1"},
		}); err != nil {
			return err
		}
		_, err := c.ExecContext(ctx, `
-- The package pass also checks for changed syntax. Only affected files
-- need a new graph. Both paths refresh method bindings.
UPDATE files SET reparse=3 WHERE language='go' AND reparse=4;
UPDATE files SET reparse=8 WHERE language='go' AND reparse=0;
UPDATE meta SET value='v60:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='go'
);`)
		return err
	}},
	// v62: a qualified script base used to keep only its last name.
	// The web grammar pass also supplies pending module and re-export
	// metadata. Check existing clauses, including embedded script blocks.
	{sql: `
CREATE TABLE IF NOT EXISTS module_bases (
  edge_id TEXT PRIMARY KEY REFERENCES edges(id) ON DELETE CASCADE,
  specifier TEXT NOT NULL,
  namespace TEXT NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_module_base_specifier ON module_bases(specifier);
UPDATE files SET reparse=9 WHERE language IN ('javascript','typescript','tsx','vue','svelte') AND reparse=0;
UPDATE meta SET value='v61:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language IN ('javascript','typescript','tsx','vue','svelte')
);`},
	// v63: revisit Rust self calls with competing targets. Reuse the
	// receiver refresh from v58 to preserve symbol handles and the journal.
	{sql: `
UPDATE files SET reparse=5 WHERE language='rust' AND reparse=0 AND EXISTS (
    SELECT 1 FROM edges e WHERE e.file_id=files.id AND e.kind='calls' AND e.dst_recv IN ('self','Self')
      AND EXISTS (SELECT 1 FROM edge_candidates ec WHERE ec.edge_id=e.id LIMIT 1 OFFSET 1)
);
UPDATE meta SET value='v62:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='rust' AND reparse=5
);`},
	// v64: the order of Python bases affects inherited calls in other
	// files too. The graph already has the source positions. Check the
	// file hash and refresh calls without parsing unchanged files.
	{sql: `
UPDATE files SET reparse=10 WHERE language='python' AND reparse=0 AND EXISTS (
    SELECT 1 FROM edges e WHERE e.file_id=files.id AND e.kind='extends' AND e.src_node_id IS NOT NULL
     GROUP BY e.src_node_id HAVING count(*)>1
);
UPDATE meta SET value='v63:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE reparse=10
);`},
	// v65: resolve Python receiver annotations and constructor assignments
	// through direct module imports. Refresh existing module metadata
	// for importers and class providers without replacing declarations.
	{sql: `
CREATE TABLE IF NOT EXISTS module_types (
    file_id TEXT NOT NULL REFERENCES files(id) ON DELETE CASCADE,
    local_name TEXT NOT NULL,
    specifier TEXT NOT NULL,
    name TEXT NOT NULL,
    PRIMARY KEY (file_id,local_name)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS idx_module_type_specifier ON module_types(specifier);
UPDATE files SET reparse=3 WHERE language='python' AND reparse IN (0,10) AND (
    EXISTS (SELECT 1 FROM nodes n WHERE n.file_id=files.id AND n.kind='class') OR
    (EXISTS (SELECT 1 FROM type_bindings b WHERE b.file_id=files.id)
     AND EXISTS (SELECT 1 FROM edges e WHERE e.file_id=files.id AND e.kind='imports')) OR
    EXISTS (SELECT 1 FROM edges e CROSS JOIN module_calls mc ON mc.edge_id=e.id
            WHERE e.file_id=files.id AND e.dst_recv='' AND mc.name<>e.dst_name)
);
UPDATE meta SET value='v64:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='python' AND reparse=3
);`},
	// v66: Java method calls and constructions now carry argument
	// counts. Refresh both sides of the link in each affected worktree.
	{sql: `
UPDATE files SET reparse=1 WHERE language='java';
UPDATE meta SET value='v65:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='java'
);`},
	// v67: store explicit argument types for Java overloads. A file
	// pending the v66 refresh can supply both in the same pass.
	{sql: `
CREATE TABLE IF NOT EXISTS java_arguments(
 edge_id TEXT PRIMARY KEY REFERENCES edges(id) ON DELETE CASCADE,
 types TEXT NOT NULL
) WITHOUT ROWID;
UPDATE meta SET value='v66:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='java' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='java';`},
	// v68: a standalone macro can hide a template in a C++ source
	// file or leave an ambiguous header indexed as C. Reuse the v59
	// template check and keep pending loop recovery in the same pass.
	{sql: `
UPDATE meta SET value='v67:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE reparse=0 AND
      (language='cpp' OR (language='c' AND path GLOB '*.h'))
);
UPDATE files SET reparse=6 WHERE reparse=0 AND
  (language='cpp' OR (language='c' AND path GLOB '*.h'));`},
	// v69: C# overloads need both the declaration types and the
	// argument types on calls, including callers in other files.
	{sql: `
UPDATE meta SET value='v68:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='csharp' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='csharp';`},
	// v70: Qualify PHP references at their source. A target may be
	// external or imported under an alias in another namespace.
	{sql: `
UPDATE meta SET value='v69:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='php' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='php';`},
	// v71: Preserve Kotlin import paths and the owner of companion
	// members. Include importable properties and marker annotations.
	{sql: `
UPDATE meta SET value='v70:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='kotlin' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='kotlin';`},
	// v72: Keep Kotlin property bindings visible to sibling methods.
	// Recheck callers that could match a variable as a static receiver.
	{sql: `
UPDATE meta SET value='v71:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='kotlin' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='kotlin';`},
	// v73: Retain the namespace and root of Ruby constructor and base
	// class references, even if a closer class has the same leaf name.
	{sql: `
UPDATE meta SET value='v72:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='ruby' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='ruby';`},
	// v74: Record array element and length argument types for Java
	// calls. Reconsider overloads that take a reference array.
	{sql: `
UPDATE meta SET value='v73:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='java' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='java';`},
	// v75: Preserve the file identity and metadata change time seen by
	// the indexer. Keep completed clean Git tokens. The next listing on
	// a system with these fields checks older rows against their hashes.
	{run: func(ctx context.Context, c Conn) error {
		return ensureColumns(ctx, c, []migrationColumn{
			{"files", "inode", "INTEGER NOT NULL DEFAULT 0"},
			{"files", "ctime_ns", "INTEGER NOT NULL DEFAULT 0"},
		})
	}},
	// v76: Recover C++ namespaces and conditional methods. Both the
	// declaration and the caller can supply a new argument count.
	{sql: `
UPDATE meta SET value='v75:' || value WHERE value<>'' AND key IN (
    SELECT 'graph_token:' || worktree FROM files WHERE language='cpp' AND reparse=0
);
UPDATE files SET reparse=1 WHERE language='cpp';`},
	// v77: A post-edit hook could update declarations, leave the prior
	// Git token in place, and miss a later undo. Keep completed graphs
	// available but require a new listing before treating one as current.
	{sql: `UPDATE meta SET value='v76:' || value WHERE key GLOB 'graph_token:*' AND value<>'';`},
}

type migrationColumn struct{ table, name, def string }

// Additive migrations may be replayed after a version rollback. All
// identifiers and type declarations here come from the migration list.
func ensureColumns(ctx context.Context, c Conn, columns []migrationColumn) error {
	for _, col := range columns {
		var exists bool
		if err := c.QueryRowContext(ctx,
			"SELECT EXISTS(SELECT 1 FROM pragma_table_info(?) WHERE name = ?)", col.table, col.name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			continue
		}
		if _, err := c.ExecContext(ctx, "ALTER TABLE "+col.table+" ADD COLUMN "+col.name+" "+col.def); err != nil {
			return err
		}
	}
	return nil
}

// wipeCodeGraph runs inside the migration's transaction, rebuilding the code
// search tables without changing their definitions and invalidating the old
// code map and outside-git built mark with the freshness tokens. Precious tables
// are kept as they are in recarto repair.
func wipeCodeGraph(ctx context.Context, c Conn) error {
	for _, table := range []string{"nodes_fts", "nodes_fts_stem", "nodes_fts_tri"} {
		var definition string
		if err := c.QueryRowContext(ctx,
			"SELECT sql FROM sqlite_master WHERE type = 'table' AND name = ?", table,
		).Scan(&definition); err != nil {
			return fmt.Errorf("read the definition of %s: %w", table, err)
		}
		if _, err := c.ExecContext(ctx, "DROP TABLE "+table); err != nil {
			return fmt.Errorf("drop %s: %w", table, err)
		}
		if _, err := c.ExecContext(ctx, definition); err != nil {
			return fmt.Errorf("recreate %s: %w", table, err)
		}
	}
	if _, err := c.ExecContext(ctx, `
DELETE FROM node_fts_rows;
DELETE FROM edge_candidates;
DELETE FROM type_bindings;
DELETE FROM edges;
DELETE FROM nodes;
DELETE FROM files;
DELETE FROM meta
 WHERE key GLOB 'graph_token:*' OR key GLOB 'arch_cache:*' OR key GLOB 'graph_built:*';
`); err != nil {
		return fmt.Errorf("empty the code graph: %w", err)
	}
	return nil
}

// Migrate applies pending migrations under an IMMEDIATE lock so that
// concurrent processes opening a fresh DB cannot double-apply.
func Migrate(db *sql.DB) error {
	ctx := context.Background()
	// Migrate runs on every Open (MCP startup, `recarto doctor`, every CLI/hook).
	// Like WriteTx it retries past transient SQLITE_BUSY: busy_timeout blocks each
	// attempt, and this bounded backoff covers the case where even that is exceeded
	// under a sustained concurrent write lock (e.g. a long graph reconcile). Without
	// it a single contended BEGIN IMMEDIATE hard-failed with "database is locked",
	// taking down MCP startup and doctor. A current store needs one version read.
	for attempt := 0; ; attempt++ {
		err := applySchema(ctx, db, migrations[:], true)
		if err == nil || !IsBusy(err) || attempt >= maxWriteRetries {
			return err
		}
		time.Sleep(busyBackoff(attempt))
	}
}

func applySchema(ctx context.Context, db *sql.DB, list []migration, fresh bool) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Fast path: a lock-free read of the schema version. Migrate runs on every
	// Open — every CLI query, every hook, every MCP startup — but a migration is
	// actually pending only just after a version bump. WAL lets this read proceed
	// even while another connection holds the write lock, so when the schema is
	// already current we return without ever taking the IMMEDIATE lock. That stops
	// a read-only open (e.g. `graph search` fired while a reconcile/index — or a
	// second recarto process — is writing) from contending for the writer and
	// hard-failing with "database is locked". Previously every Open did an
	// unconditional BEGIN IMMEDIATE, so a steady read workload competed with any
	// in-flight writer and intermittently SQLITE_BUSY-failed under load.
	var current int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return err
	}
	if current >= len(list) {
		return nil
	}
	return migratePending(ctx, conn, list, fresh)
}

func migratePending(ctx context.Context, conn *sql.Conn, list []migration, fresh bool) error {
	// Slow path: a migration is pending. Take the IMMEDIATE write lock and
	// re-read user_version under it — another process may have applied the
	// migrations between our lock-free read and acquiring the lock, so the apply
	// loop starts from the version observed inside the transaction, not the
	// fast-path read.
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return err
	}
	rollback := func(e error) error {
		_, _ = conn.ExecContext(ctx, "ROLLBACK")
		return e
	}

	var current int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&current); err != nil {
		return rollback(err)
	}
	if current < 0 {
		return rollback(fmt.Errorf("invalid schema version %d", current))
	}
	if current >= len(list) {
		// A newer binary may have won the lock. Never lower its version
		// stamp or its next open could replay completed migrations.
		_, err := conn.ExecContext(ctx, "ROLLBACK")
		return err
	}
	// Check emptiness only under the same lock as the version recheck.
	// An unversioned database may already contain tables. In that case
	// preserve the ordinary migration path, including any errors.
	if fresh && current == 0 && len(list) >= freshVersion {
		var empty bool
		if err := conn.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM sqlite_schema)").Scan(&empty); err != nil {
			return rollback(err)
		}
		if empty {
			if _, err := conn.ExecContext(ctx, freshSchema); err != nil {
				return rollback(fmt.Errorf("create schema %d: %w", freshVersion, err))
			}
			current = freshVersion
		}
	}
	for i := current; i < len(list); i++ {
		if err := list[i].apply(ctx, conn); err != nil {
			return rollback(fmt.Errorf("migration %d: %w", i+1, err))
		}
	}
	// PRAGMA user_version does not accept bound params; format the literal int.
	if _, err := conn.ExecContext(ctx,
		fmt.Sprintf("PRAGMA user_version = %d", len(list))); err != nil {
		return rollback(err)
	}
	if _, err := conn.ExecContext(ctx, "COMMIT"); err != nil {
		return rollback(err)
	}
	return nil
}

// apply runs m on c, inside the caller's migration transaction.
func (m migration) apply(ctx context.Context, c Conn) error {
	if m.sql != "" {
		if _, err := c.ExecContext(ctx, m.sql); err != nil {
			return err
		}
	}
	if m.run == nil {
		return nil
	}
	return m.run(ctx, c)
}
