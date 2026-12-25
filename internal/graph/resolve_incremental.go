package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// ResolveIncremental updates references affected by a small edit. The
// caller captures old before changing the worktree-relative dirtyPaths.
// Every edge in an edited file needs fresh targets. Unchanged files can
// depend on that edit in several ways.
//
//   - A target's simple name, qualified name or C# attribute shorthand
//     changed. nameSeqs includes declaration identity, order, dispatch,
//     visibility and parent. A change can affect even an unresolved call,
//     for example when its number of possible targets drops below the cap.
//   - Inheritance or interface membership changed. Include the methods
//     of affected types and follow moved bases to their callers. A Python
//     hierarchy edit can require a full resolve (see structureChanged).
//   - An edited file may supply or obscure a package name or an import,
//     including when the imported symbol is called under a different name.
//   - A Python module re-exported a name from a changed file. Refresh
//     imports of both its previous and current names. Creating or deleting
//     a module may also change how a dotted path is interpreted.
//
// Keep these dependencies in sync with the full resolver. The fixture
// and edit tests compare both strategies using stable source positions.
func (e *Engine) ResolveIncremental(ctx context.Context, worktree string, dirtyPaths []string, old dirtyState, derived []string) error {
	if len(dirtyPaths) == 0 {
		return nil
	}
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		// Per-attempt scratch tables (WriteTx may retry on SQLITE_BUSY): DROP first
		// so a retried body starts clean, regardless of connection reuse.
		for _, ddl := range []string{
			`DROP TABLE IF EXISTS _dirty_paths`,
			`CREATE TEMP TABLE _dirty_paths(path TEXT PRIMARY KEY)`,
			`DROP TABLE IF EXISTS _affected_names`,
			`CREATE TEMP TABLE _affected_names(name TEXT PRIMARY KEY)`,
			`DROP TABLE IF EXISTS _affected_imports`,
			`CREATE TEMP TABLE _affected_imports(name TEXT PRIMARY KEY)`,
			newCallScope,
		} {
			if _, err := c.ExecContext(ctx, ddl); err != nil {
				return err
			}
		}

		if err := insertValues(ctx, c, `INSERT OR IGNORE INTO _dirty_paths(path) VALUES (?)`, dirtyPaths); err != nil {
			return err
		}
		// Names whose nodes changed identity, parent or same-name order (see
		// nameSeqs), with their qualified names; every other name kept its node
		// ids, so its edges elsewhere still resolve exactly as before.
		newSeqs, err := nameSeqs(ctx, c, worktree, dirtyPaths)
		if err != nil {
			return err
		}
		names := changedNames(old.seqs, newSeqs)
		if err := insertValues(ctx, c, `INSERT OR IGNORE INTO _affected_names(name) VALUES (?)`, names); err != nil {
			return err
		}
		// The PHP source spelling may be an alias or use different case.
		// A target deletion, addition or namespace move can change the
		// binding without changing the importing file.
		if len(names) != 0 {
			if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
  SELECT e.id FROM files f CROSS JOIN edges e ON e.file_id=f.id
   WHERE f.worktree=? AND f.language='php' AND e.syntax GLOB 'php_*'
     AND e.dst_recv COLLATE NOCASE IN (SELECT name FROM _affected_names)`, worktree); err != nil {
				return err
			}
		}
		// A dirty class that gained or lost an extends edge (structureChanged)
		// changes which calls its methods answer by interface dispatch. Methods it
		// dropped changed their sequence above; these are the ones it still has.
		if len(derived) > 0 {
			derivedJSON, err := json.Marshal(derived)
			if err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _affected_names(name)
  SELECT m.name FROM files f
    JOIN nodes x  ON x.file_id = f.id
    JOIN edges cm ON cm.src_node_id = x.id AND cm.kind = 'contains'
    JOIN nodes m  ON m.id = cm.dst_node_id AND m.kind = 'method'
   WHERE f.worktree = ? AND (f.path IN (SELECT path FROM _dirty_paths) OR x.dispatch GLOB 'partial:*')
     AND x.qualified_name IN (SELECT value FROM json_each(?))`, worktree, string(derivedJSON)); err != nil {
				return err
			}
		}
		if err := insertValues(ctx, c, `INSERT OR IGNORE INTO _affected_imports(name) VALUES (?)`, old.imports); err != nil {
			return err
		}
		// ... and the names they import by module, which an import elsewhere may
		// take as a re-export (resolvePythonModules)
		if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _affected_imports(name)
  SELECT e.dst_name FROM edges e JOIN files f ON f.id = e.file_id
   WHERE f.worktree = ? AND f.path IN (SELECT path FROM _dirty_paths)
     AND e.kind = 'imports' AND e.dst_recv <> ''`, worktree); err != nil {
			return err
		}

		// Affected edges: (A) every edge in a dirty file — re-inserted unresolved by
		// the reconcile — and (C) every edge anywhere whose dst_name matches an
		// added-or-removed name.
		if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
  SELECT e.id FROM edges e JOIN files f ON f.id = e.file_id
   WHERE f.worktree = ? AND f.path IN (SELECT path FROM _dirty_paths)`, worktree); err != nil {
			return err
		}
		if err := scopeModuleCalls(ctx, c, worktree, dirtyPaths, old.modules); err != nil {
			return err
		}
		// Driven from the name tables (idx_edges_dstname), not the worktree's files.
		if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
  SELECT e.id FROM _affected_names a
  CROSS JOIN edges e ON e.dst_name = a.name
  JOIN files f ON f.id = e.file_id
   WHERE f.worktree = ?`, worktree); err != nil {
			return err
		}
		// A change to a field or property can affect a call with a different
		// method name, e.g. x.Value.Run() after the type of Value changed.
		if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
  SELECT r.edge_id FROM _affected_names a
  CROSS JOIN member_receivers r ON r.member=a.name
  CROSS JOIN edges e ON e.id=r.edge_id
  JOIN files f ON f.id=e.file_id
 WHERE f.worktree=?`, worktree); err != nil {
			return err
		}
		// ... and (c) every module-naming import of a name a dirty file imports so:
		// only imports follow a re-export, so no call or base re-resolves for it
		if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
  SELECT e.id FROM _affected_imports a
  CROSS JOIN edges e ON e.dst_name = a.name
  JOIN files f ON f.id = e.file_id
   WHERE f.worktree = ? AND e.kind = 'imports' AND e.dst_recv <> ''`, worktree); err != nil {
			return err
		}

		if err := noteBases(ctx, c, old.bases); err != nil {
			return err
		}

		// Inheritance and imports are inputs to the call passes. Save the
		// original targets above, then apply the same rules as full indexing.
		if err := resolveReferences(ctx, c, worktree, `id IN (SELECT edge_id FROM _resolve_scope)`); err != nil {
			return err
		}
		if err := moveBases(ctx, c, worktree, append(derived, changedEmbeddings(old.seqs, newSeqs)...)); err != nil {
			return err
		}

		// Use full resolution's strategy order on the affected calls.
		if err := finishCallScope(ctx, c, worktree); err != nil {
			return err
		}

		for _, ddl := range []string{
			`DROP TABLE IF EXISTS _affected_names`,
			`DROP TABLE IF EXISTS _affected_imports`,
			`DROP TABLE IF EXISTS _dirty_paths`,
			`DROP TABLE IF EXISTS _old_bases`,
			`DROP TABLE IF EXISTS _base_before`,
		} {
			if _, err := c.ExecContext(ctx, ddl); err != nil {
				return err
			}
		}
		return nil
	})
}

const dropCallScope = dropReceiverTypes + `DROP TABLE IF EXISTS _resolve_scope; DROP TABLE IF EXISTS _cand;`

const newCallScope = dropCallScope + receiverTypes + `CREATE INDEX recv_types_id ON recv_types(edge_id);

CREATE TEMP TABLE _resolve_scope(edge_id TEXT PRIMARY KEY);
CREATE TEMP TABLE _cand(edge_id TEXT NOT NULL, dst_node_id TEXT NOT NULL, confidence REAL NOT NULL,
    method TEXT NOT NULL, PRIMARY KEY (edge_id, dst_node_id)) WITHOUT ROWID;`

func finishCallScope(ctx context.Context, c store.Conn, worktree string) error {
	if err := resolveChangedCalls(ctx, c, worktree); err != nil {
		return err
	}
	if err := resolveDependentCalls(ctx, c, worktree, false); err != nil {
		return err
	}
	_, err := c.ExecContext(ctx, dropCallScope)
	return err
}

func resolveChangedCalls(ctx context.Context, c store.Conn, worktree string) error {
	if _, err := c.ExecContext(ctx, scopedReceiverTypes, worktree); err != nil {
		return err
	}
	if _, err := c.ExecContext(ctx, rustSelfMethods); err != nil {
		return err
	}
	var python, needOrder bool
	if err := c.QueryRowContext(ctx, `SELECT NOT EXISTS(SELECT 1 FROM python_mro), EXISTS(SELECT 1 `+changedCalls+`
 WHERE ef.language='python' AND ed.kind='calls' AND ed.dst_recv<>'')`).Scan(&needOrder, &python); err != nil {
		return err
	}
	if python {
		if err := bindPythonTypes(ctx, c, worktree); err != nil {
			return err
		}
	}
	if python && needOrder {
		if err := pythonMethodOrder(ctx, c, worktree); err != nil {
			return err
		}
	}
	if _, err := c.ExecContext(ctx, changedDerivedReceivers, worktree); err != nil {
		return err
	}
	if err := resolveScopedCalls(ctx, c, worktree, incrementalCallStrategies); err != nil {
		return err
	}

	return nil
}

// Resolve only the requested edges, preserving unchanged candidate rows.
// Argument-dependent construction reuses the same constructor strategies.
func resolveScopedCalls(ctx context.Context, c store.Conn, worktree string, strategies []string) error {
	for _, strat := range strategies {
		if _, err := c.ExecContext(ctx, strat, worktree); err != nil {
			return err
		}
	}
	if err := preferOverloads(ctx, c, worktree, nil); err != nil {
		return err
	}
	for _, stmt := range []string{`
DELETE FROM edge_candidates
 WHERE edge_id IN (SELECT edge_id FROM _resolve_scope)
   AND NOT EXISTS (SELECT 1 FROM _cand n
                    WHERE n.edge_id = edge_candidates.edge_id AND n.dst_node_id = edge_candidates.dst_node_id
                      AND n.confidence = edge_candidates.confidence AND n.method = edge_candidates.method)`, `
INSERT OR REPLACE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT n.edge_id, n.dst_node_id, n.confidence, n.method FROM _cand n
 WHERE NOT EXISTS (SELECT 1 FROM edge_candidates ec
                    WHERE ec.edge_id = n.edge_id AND ec.dst_node_id = n.dst_node_id
                      AND ec.confidence = n.confidence AND ec.method = n.method)`,
	} {
		if _, err := c.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}

	// Denormalize the best candidate onto edges.dst_node_id (scoped), writing
	// only the edges whose winner changed.
	_, err := c.ExecContext(ctx, `
UPDATE edges SET dst_node_id = (`+scopedBest+`)
 WHERE kind = 'calls' AND id IN (SELECT edge_id FROM _resolve_scope)
   AND dst_node_id IS NOT (`+scopedBest+`)`)
	return err
}

// scopedBest is the denormalize pick for one call edge (correlated on edges):
// highest confidence, then same file, same top-level directory, stable order.
const scopedBest = `
  SELECT ec.dst_node_id FROM edge_candidates ec
    JOIN nodes n  ON n.id = ec.dst_node_id
    JOIN files mf ON mf.id = n.file_id
    JOIN files ef ON ef.id = edges.file_id
   WHERE ec.edge_id = edges.id
   ORDER BY ec.confidence DESC,
     CASE WHEN mf.id = edges.file_id THEN 0 ELSE 1 END,
     CASE WHEN substr(mf.path,1,instr(mf.path,'/')) = substr(ef.path,1,instr(ef.path,'/'))
          THEN 0 ELSE 1 END,
     mf.path, n.start_byte, ec.dst_node_id
   LIMIT 1`

// dirtyState is what the dirty files held before a reconcile rewrote them, which
// ResolveIncremental scopes by: their name sequences (nameSeqs), the names they
// imported (importsForPaths), their module keys and the extends edges the rewrite
// re-creates or unlinks, with their targets (baseTargets).
type dirtyState struct {
	paths     []string
	structure map[string]struct{}
	seqs      map[string][]seqElem
	imports   []string
	modules   moduleSnapshot
	bases     map[baseKey]baseTarget
}

// baseKey identifies an extends edge across a reindex: its file, its class's
// qualified name, and the base it names (name and module).
type baseKey struct{ path, class, name, module string }

// baseTarget identifies an extends edge's target across a reindex, by its file
// and qualified name; the zero value is no target.
type baseTarget struct{ path, name string }

// captureDirty reads paths' dirtyState from the current index; call it before
// reindexing them.
func (e *Engine) captureDirty(ctx context.Context, worktree string, paths []string) (dirtyState, error) {
	d := dirtyState{paths: paths}
	var err error
	if d.seqs, err = nameSeqs(ctx, e.st.DB, worktree, paths); err != nil {
		return d, err
	}
	if d.imports, err = e.importsForPaths(ctx, worktree, paths); err != nil {
		return d, err
	}
	if d.modules, err = moduleKeys(ctx, e.st.DB, worktree, paths); err != nil {
		return d, err
	}
	if d.bases, err = e.baseTargets(ctx, worktree, paths); err != nil {
		return d, err
	}
	d.structure, err = e.extendsSigForPaths(ctx, worktree, paths)
	return d, err
}

// resolveChanges applies the same invalidation rules after a post-edit hook
// and after a batch reconcile. A zero dirtyState requests a full resolve,
// including first indexes and recovery after interrupted writes.
func (e *Engine) resolveChanges(ctx context.Context, worktree string, before dirtyState, progress Progress) error {
	if len(before.paths) == 0 {
		return e.Resolve(ctx, worktree, progress)
	}
	after, err := e.extendsSigForPaths(ctx, worktree, before.paths)
	if err != nil {
		return err
	}
	full, derived, err := e.structureChanged(ctx, worktree, before.structure, after)
	if err != nil {
		return err
	}
	if full {
		return e.Resolve(ctx, worktree, progress)
	}
	progress.Phase("resolving references")
	return e.ResolveIncremental(ctx, worktree, before.paths, before, derived)
}

// baseTargets returns the target of every extends edge in the given paths, which
// their reindex re-creates unresolved, or pointing into them, which it unlinks
// by deleting the target.
func (e *Engine) baseTargets(ctx context.Context, worktree string, paths []string) (map[baseKey]baseTarget, error) {
	out := map[baseKey]baseTarget{}
	if len(paths) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(paths)+1)
	args = append(args, worktree)
	for _, p := range paths {
		args = append(args, p)
	}
	rows, err := e.st.DB.QueryContext(ctx, `
SELECT sf.path, COALESCE(src.qualified_name, ''), e.dst_name, e.dst_recv,
       COALESCE(tf.path, ''), COALESCE(t.qualified_name, '')
  FROM files sf
  CROSS JOIN edges e ON e.file_id = sf.id AND e.kind IN `+typeEdgeKinds+`
  LEFT JOIN nodes src ON src.id = e.src_node_id
  LEFT JOIN nodes t ON t.id = e.dst_node_id
  LEFT JOIN files tf ON tf.id = t.file_id
 WHERE sf.worktree = ? AND sf.path IN (`+placeholders(len(paths))+`)
UNION
SELECT sf.path, COALESCE(src.qualified_name, ''), e.dst_name, e.dst_recv, tf.path, t.qualified_name
  FROM files tf
  CROSS JOIN nodes t ON t.file_id = tf.id
  CROSS JOIN edges e ON e.dst_node_id = t.id AND e.kind IN `+typeEdgeKinds+`
  JOIN files sf ON sf.id = e.file_id
  LEFT JOIN nodes src ON src.id = e.src_node_id
 WHERE tf.worktree = ? AND tf.path IN (`+placeholders(len(paths))+`)`, append(args, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k baseKey
		var t baseTarget
		if err := rows.Scan(&k.path, &k.class, &k.name, &k.module, &t.path, &t.name); err != nil {
			return nil, err
		}
		out[k] = t
	}
	return out, rows.Err()
}

// noteBases records in _base_before the target each extends edge in
// _resolve_scope had before this resolve: old's, for one the reindex re-created
// or unlinked, else its own. An edge a dirty file did not have before is no
// move: a new non-Python extends edge is structureChanged's derived scope, a
// Python one a full Resolve.
func noteBases(ctx context.Context, c store.Conn, old map[baseKey]baseTarget) error {
	for _, ddl := range []string{
		`DROP TABLE IF EXISTS _old_bases`,
		`CREATE TEMP TABLE _old_bases(path TEXT, class TEXT, name TEXT, module TEXT, tpath TEXT, tname TEXT,
		   PRIMARY KEY (path, class, name, module)) WITHOUT ROWID`,
		`DROP TABLE IF EXISTS _base_before`,
		`CREATE TEMP TABLE _base_before(edge_id TEXT PRIMARY KEY, tpath TEXT, tname TEXT)`,
	} {
		if _, err := c.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	if len(old) > 0 {
		stmt, err := c.PrepareContext(ctx, `INSERT OR REPLACE INTO _old_bases VALUES (?,?,?,?,?,?)`)
		if err != nil {
			return err
		}
		// Each Exec reports its own failure; Close only releases the statement.
		defer func() { _ = stmt.Close() }()
		for k, t := range old {
			if _, err := stmt.ExecContext(ctx, k.path, k.class, k.name, k.module, t.path, t.name); err != nil {
				return err
			}
		}
	}
	_, err := c.ExecContext(ctx, `
INSERT INTO _base_before(edge_id, tpath, tname)
SELECT e.id, COALESCE(ob.tpath, tf.path, ''), COALESCE(ob.tname, t.qualified_name, '')
  FROM _resolve_scope rs
  CROSS JOIN edges e ON e.id = rs.edge_id AND e.kind IN `+typeEdgeKinds+`
  JOIN files sf ON sf.id = e.file_id
  LEFT JOIN nodes src ON src.id = e.src_node_id
  LEFT JOIN nodes t ON t.id = e.dst_node_id
  LEFT JOIN files tf ON tf.id = t.file_id
  LEFT JOIN _old_bases ob ON ob.path = sf.path AND ob.class = COALESCE(src.qualified_name, '')
       AND ob.name = e.dst_name AND ob.module = e.dst_recv
 WHERE ob.path IS NOT NULL OR sf.path NOT IN (SELECT path FROM _dirty_paths)`)
	return err
}

// moveBases re-resolves the calls an extends edge whose target moved may resolve
// through: one on a receiver typed as its class or a subclass, or written in one
// with super(), base or this, which climb the base (stratInherited), and one on a receiver
// typed as the base's name, which may dispatch to the class's override
// (stratInterface). A receiver's type is any binding of its name in the call's
// file, wherever in scope. Their call edges join _resolve_scope before the call
// passes run, which set every scoped call's target afresh.
func moveBases(ctx context.Context, c store.Conn, worktree string, derived []string) error {
	for _, ddl := range []string{`DROP TABLE IF EXISTS _moved`, `DROP TABLE IF EXISTS _moved_calls`} {
		if _, err := c.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	if _, err := c.ExecContext(ctx, `
CREATE TEMP TABLE _moved AS
SELECT e.src_node_id AS class_id, e.dst_name AS base,
       e.syntax NOT IN ('qualified_type','module_base') AS inherit
  FROM _base_before b
  CROSS JOIN edges e ON e.id = b.edge_id
  LEFT JOIN nodes t ON t.id = e.dst_node_id
  LEFT JOIN files tf ON tf.id = t.file_id
 WHERE e.src_node_id IS NOT NULL
   AND (b.tpath <> COALESCE(tf.path, '') OR b.tname <> COALESCE(t.qualified_name, ''))`); err != nil {
		return err
	}
	// A C# or Java base can be added, removed or replaced while the derived type
	// keeps all of its own methods. Calls typed as it or any descendant
	// can still change their inherited target. Include removed types by
	// name even if they no longer have a node.
	changed, err := changedTypeNames(derived)
	if err != nil {
		return err
	}
	if len(derived) > 0 {
		if _, err := c.ExecContext(ctx, `
INSERT INTO _moved(class_id,base,inherit)
 SELECT n.id, '', 1 FROM nodes n JOIN files f ON f.id = n.file_id
  WHERE f.worktree = ? AND f.language IN ('csharp','java')
    AND n.qualified_name IN (SELECT value FROM json_each(?))
    AND n.kind IN ('class','interface','record')`, worktree, changed); err != nil {
			return err
		}
	}
	if len(derived) == 0 {
		var moved bool
		if err := c.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM _moved)`).Scan(&moved); err != nil {
			return err
		}
		if !moved {
			_, err := c.ExecContext(ctx, `DROP TABLE _moved`)
			return err
		}
	}
	if _, err := c.ExecContext(ctx, `
CREATE TEMP TABLE _moved_calls AS
WITH RECURSIVE down(id) AS (
  -- Only typed interface dispatch uses a script's qualified base.
  SELECT class_id FROM _moved WHERE inherit
  UNION
  SELECT peer.id FROM down CROSS JOIN nodes part ON part.id=down.id `+partialPeers+`
  UNION
  SELECT ext.src_node_id FROM down CROSS JOIN edges ext ON ext.dst_node_id = down.id AND ext.kind IN `+typeEdgeKinds+`
   WHERE ext.src_node_id IS NOT NULL
), types(name) AS (
  SELECT DISTINCT n.name FROM down CROSS JOIN nodes n ON n.id = down.id
  UNION SELECT n.qualified_name FROM down CROSS JOIN nodes n ON n.id = down.id
  UNION SELECT value FROM json_each(?)
  -- A Java receiver can name a nested class without its package.
  UNION SELECT substr(name, instr(name,'.')+1) FROM types WHERE instr(name,'.')>0
), overrides(base, name) AS MATERIALIZED (
  SELECT DISTINCT mv.base, m.name
    FROM _moved mv CROSS JOIN edges cm ON cm.src_node_id = mv.class_id AND cm.kind = 'contains'
    JOIN nodes m ON m.id = cm.dst_node_id AND m.kind = 'method'
  UNION
  SELECT mv.base, m.name
    FROM _moved mv CROSS JOIN nodes part ON part.id=mv.class_id `+partialPeers+`
    CROSS JOIN edges cm ON cm.src_node_id = peer.id AND cm.kind = 'contains'
    JOIN nodes m ON m.id = cm.dst_node_id AND m.kind = 'method'
)
SELECT ed.id AS edge_id
  FROM types CROSS JOIN type_bindings tb ON tb.type_name = types.name
  JOIN files f ON f.id = tb.file_id AND f.worktree = ?
  CROSS JOIN edges ed ON ed.file_id = tb.file_id AND ed.dst_recv = tb.name AND ed.kind = 'calls'
UNION
SELECT r.edge_id
  FROM types CROSS JOIN call_results r ON r.type_name=types.name AND r.type_name<>''
  CROSS JOIN edges ed ON ed.id=r.edge_id
  JOIN files f ON f.id=ed.file_id AND f.worktree=?
UNION
SELECT r.edge_id
  FROM types CROSS JOIN type_bindings tb ON tb.type_name=types.name AND tb.member_owner<>''
  JOIN files df ON df.id=tb.file_id AND df.worktree=?
  CROSS JOIN member_receivers r ON r.member=tb.name
  CROSS JOIN edges ed ON ed.id=r.edge_id
  JOIN files f ON f.id=ed.file_id AND f.worktree=df.worktree
UNION
SELECT ed.id FROM files f CROSS JOIN edges ed ON ed.file_id = f.id AND ed.kind = 'calls'
 WHERE EXISTS (SELECT 1 FROM types) AND f.worktree = ? AND ed.dst_recv IN (SELECT name FROM types)
UNION
SELECT ed.id
  FROM down CROSS JOIN nodes k ON k.id = down.id
  CROSS JOIN edges ed ON ed.file_id = k.file_id AND ed.kind = 'calls' AND ed.dst_recv IN ('super()', 'super', 'base', 'this', '') AND ed.syntax <> 'new'
 WHERE k.start_byte <= ed.start_byte AND ed.start_byte < k.end_byte
UNION
SELECT ed.id
  -- Check each bound receiver once. A common method name can have
  -- thousands of calls in unrelated files and many overrides.
  FROM (SELECT DISTINCT base FROM overrides) o
  CROSS JOIN type_bindings tb ON tb.type_name = o.base
  JOIN files f ON f.id = tb.file_id AND f.worktree = ?
  CROSS JOIN edges ed INDEXED BY idx_edges_file ON ed.file_id = tb.file_id AND ed.dst_recv = tb.name AND ed.kind = 'calls'
  CROSS JOIN overrides hit ON hit.base = o.base AND hit.name = ed.dst_name`,
		changed, worktree, worktree, worktree, worktree, worktree); err != nil {
		return err
	}
	for _, stmt := range []string{
		`DELETE FROM _moved_calls WHERE edge_id IN (SELECT edge_id FROM _resolve_scope)`,
		`INSERT OR IGNORE INTO _resolve_scope(edge_id) SELECT edge_id FROM _moved_calls`,
		`DROP TABLE _moved`, `DROP TABLE _moved_calls`,
	} {
		if _, err := c.ExecContext(ctx, stmt); err != nil {
			return err
		}
	}
	return nil
}

// Bind a single JSON array so the number of derived types cannot exceed
// SQLite's parameter limit. Call sites can use simple or qualified names.
func changedTypeNames(derived []string) (string, error) {
	if len(derived) == 0 {
		return "[]", nil
	}
	typeNames := make([]string, 0, len(derived)*2)
	for _, qn := range derived {
		typeNames = append(typeNames, qn)
		if i := strings.LastIndexByte(qn, '.'); i >= 0 {
			typeNames = append(typeNames, qn[i+1:])
		}
	}
	encoded, err := json.Marshal(typeNames)
	return string(encoded), err
}

// Materialize just the changed receivers before running the shared
// strategies. Keep ties between equally local bounds, as full resolve does.
var scopedReceiverTypes = `
INSERT INTO recv_types(edge_id,dst_name,ef_language,syntax,type_name,file_id,local_class,rooted,arg_count)
SELECT DISTINCT ed.id,ed.dst_name,ef.language,ed.syntax,tb.type_name,ed.file_id,
       ef.language='python' AND EXISTS (
          SELECT 1 FROM nodes lc WHERE lc.file_id=ed.file_id AND lc.kind='class'
            AND lc.name=` + leafSQL("tb.type_name") + `),tb.rooted,ed.arg_count
` + changedCalls + `
  CROSS JOIN type_bindings tb ON ` + receiverInScope("ed.dst_recv") + `
 WHERE ef.worktree=?1 AND ed.kind='calls' AND ed.dst_recv<>'' AND ed.syntax NOT IN ('new','result')`

// Preserve full resolution's precedence. Only the receiver table and
// the edge source change when an edit limits the set of calls.
var incrementalCallStrategies = []string{
	stratLocal,
	stratSelf,
	changedImportedCalls,
	changedReexportedCalls,
	typedReceivers("_cand"),
	goPromoted("_cand"),
	inheritedReceivers("_cand", changedCalls),
	stratStatic,
	interfaceReceivers("_cand"),
	stratNameFallback,
	stratImplicitCtor,
}

// maxIncrementalDirty caps how many changed files still take the incremental
// resolve path. Above it, a reconcile is treated as a sweeping change (a branch
// switch, a bulk format) and a single full Resolve is both simpler and no slower
// than re-resolving a near-worktree-sized affected set. The bound also keeps the
// pre-state capture's parametrized IN lists small.
const maxIncrementalDirty = 200

// incrementalPaths excludes only files already confirmed identical by
// content hash. Above the bound, leave the snapshot empty for a full resolve.
func incrementalPaths(dirty []string, touched []parsedFile) []string {
	n := len(dirty) - len(touched)
	if n <= 0 || n > maxIncrementalDirty {
		return nil
	}
	if len(touched) == 0 {
		return dirty
	}
	unchanged := make(map[string]bool, len(touched))
	for i := range touched {
		unchanged[touched[i].path] = true
	}
	paths := make([]string, 0, n)
	for _, path := range dirty {
		if !unchanged[path] {
			paths = append(paths, path)
		}
	}
	return paths
}

// importsForPaths returns the names the given worktree-relative paths import by
// module in the CURRENT index (which an import elsewhere may resolve through, as
// a re-export). Called pre-reindex to record what a dirty file imported (see
// ResolveIncremental). Paths are bounded by maxIncrementalDirty, so a single
// parametrized IN is fine.
func (e *Engine) importsForPaths(ctx context.Context, worktree string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(paths)+1)
	args = append(args, worktree)
	for _, p := range paths {
		args = append(args, p)
	}
	rows, err := e.st.DB.QueryContext(ctx, `
SELECT DISTINCT e.dst_name FROM edges e JOIN files f ON f.id = e.file_id
 WHERE f.worktree = ? AND f.path IN (`+placeholders(len(paths))+`)
   AND e.kind = 'imports' AND e.dst_recv <> '' AND e.dst_name <> ''`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var imports []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		imports = append(imports, s)
	}
	return imports, rows.Err()
}

// A declaration can keep its node ID when its visibility, signature
// or containing partial type changes. Compare all the resolution inputs
// directly so incremental callers are revisited after those edits.
type declarationKey struct {
	identity, dispatch, parameters string
	resultType, awaitedType        string
	ordinal                        int
	local, private                 bool
	callParameters
}

type seqElem struct {
	node, owner   declarationKey
	qn, goPackage string
}

// nameSeqs returns, per "path\x00name", the nodes bearing that name in paths, in
// nodeOrderSQL order. writeFileGraph keeps a node's id exactly when its identity
// and ordinal survive (reuseNodeIDs), and a resolver reads a target node only by
// its name, identity, parent, visibility and order among same-named nodes of its
// file — so where a name's sequence is unchanged across a reindex, every edge
// elsewhere that may target it resolves exactly as before.
func nameSeqs(ctx context.Context, q store.Conn, worktree string, paths []string) (map[string][]seqElem, error) {
	out := map[string][]seqElem{}
	if len(paths) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(paths)+1)
	args = append(args, worktree)
	for _, p := range paths {
		args = append(args, p)
	}
	type row struct {
		path, name, parent string
		elem               seqElem
	}
	var all []row
	idents := map[string]declarationKey{}
	seen := map[string]int{} // path + identity -> nodes numbered so far
	err := scan(ctx, q, `
SELECT f.path, f.go_package, n.id, n.kind, n.qualified_name, n.name, n.dispatch, n.local_end_byte > 0,
       n.min_args, n.param_count, n.variadic, n.parameters, n.is_private, n.result_type, n.awaited_type,
       COALESCE((SELECT cm.src_node_id FROM edges cm
                  WHERE cm.dst_node_id = n.id AND cm.kind = 'contains' LIMIT 1), '')
  FROM files f JOIN nodes n ON n.file_id = f.id
 WHERE f.worktree = ? AND f.path IN (`+placeholders(len(paths))+`)
 ORDER BY f.path, `+nodeOrderSQL, func(rows *sql.Rows) error {
		var r row
		var id, kind string
		n := &r.elem.node
		if err := rows.Scan(&r.path, &r.elem.goPackage, &id, &kind, &r.elem.qn, &r.name, &n.dispatch, &n.local,
			&n.minArgs, &n.paramCount, &n.variadic, &n.parameters, &n.private, &n.resultType, &n.awaitedType,
			&r.parent); err != nil {
			return err
		}
		n.identity = nodeIdentity(kind, r.elem.qn, r.name)
		k := r.path + "\x00" + n.identity
		n.ordinal = seen[k]
		seen[k]++
		idents[id] = *n
		all = append(all, r)
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}
	for _, r := range all {
		el := r.elem
		el.owner = idents[r.parent]
		key := r.path + "\x00" + r.name
		out[key] = append(out[key], el)
	}
	if err := memberSignatures(ctx, q, len(paths), args, out); err != nil {
		return nil, err
	}
	return out, nil
}

// A field can change a promoted method without editing any method.
// Revisit calls through either the previous or the new receiver type.
func changedEmbeddings(before, after map[string][]seqElem) []string {
	var names []string
	for _, seqs := range [2]map[string][]seqElem{before, after} {
		for key, seq := range seqs {
			for _, el := range seq {
				if strings.HasPrefix(el.node.dispatch, "embed,") && !slices.Equal(before[key], after[key]) {
					names = append(names, el.qn)
				}
			}
		}
	}
	return names
}

// changedNames returns the names whose nameSeqs sequence differs between before
// and after, plus their qualified names and C# attribute shorthand.
func changedNames(before, after map[string][]seqElem) []string {
	set := map[string]struct{}{}
	for _, d := range [2][2]map[string][]seqElem{{before, after}, {after, before}} {
		for k, a := range d[0] {
			b := d[1][k]
			if slices.Equal(a, b) {
				continue
			}
			_, name, _ := strings.Cut(k, "\x00")
			set[name] = struct{}{}
			// A use of [Audit] depends on declarations of AuditAttribute.
			if short, ok := strings.CutSuffix(name, "Attribute"); ok {
				set[short] = struct{}{}
			}
			for _, el := range slices.Concat(a, b) {
				set[el.qn] = struct{}{}
			}
		}
	}
	delete(set, "")
	return slices.Collect(maps.Keys(set))
}

// extendsSigForPaths returns a set identifying the `extends`/`implements` edges
// the given paths currently contribute, keyed by "<deriving qualified_name>\x00<node
// id>\x00<base name>\x00<base module>" (the module a Python base names; else
// empty), and the Python files among them, keyed "\x00\x00<path>".
// structureChanged compares the set before and after a reconcile to tell whether
// a dirty file changed the interface/base structure or the Python modules others
// name — the cases the name-scoped incremental resolve cannot bound (see
// ResolveIncremental). The key names the DECLARATION that carries the edge,
// including its partial type information. A change to a type parameter
// list or a move between Rust impls can change which methods answer an
// interface call even when the owner and base names stay the same.
// A shift in source position alone preserves both the node ID and the key.
func (e *Engine) extendsSigForPaths(ctx context.Context, worktree string, paths []string) (map[string]struct{}, error) {
	sig := map[string]struct{}{}
	if len(paths) == 0 {
		return sig, nil
	}
	args := make([]any, 0, len(paths)+1)
	args = append(args, worktree)
	for _, p := range paths {
		args = append(args, p)
	}
	rows, err := e.st.DB.QueryContext(ctx, `
SELECT COALESCE(src.qualified_name, ''), COALESCE(src.id, ''), COALESCE(src.dispatch,''), e.dst_name, CASE WHEN e.rooted THEN '::' ELSE '' END || e.dst_recv, f.language = 'python',
       CASE WHEN f.language='python' THEN row_number() OVER (PARTITION BY src.id ORDER BY e.start_byte) ELSE 0 END
  FROM edges e
  JOIN files f   ON f.id = e.file_id
  LEFT JOIN nodes src ON src.id = e.src_node_id
 WHERE f.worktree = ? AND e.kind IN `+typeEdgeKinds+`
   AND f.path IN (`+placeholders(len(paths))+`)
UNION ALL
SELECT '', '', '', '', path, 1, 0 FROM files
 WHERE worktree = ? AND language = 'python' AND path IN (`+placeholders(len(paths))+`)
UNION ALL
SELECT '',n.id,n.signature,'','',1,-1 FROM files f CROSS JOIN nodes n ON n.file_id=f.id
 WHERE f.worktree=? AND f.language='python' AND n.kind='class' AND f.path IN (`+placeholders(len(paths))+`)`,
		slices.Concat(args, args, args)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var s, id, owner, d, m string
		var py bool
		var position int
		if err := rows.Scan(&s, &id, &owner, &d, &m, &py, &position); err != nil {
			return nil, err
		}
		if position < 0 {
			// A dynamically computed base may add no extends edge.
			if !plainPythonClass.MatchString(owner) {
				sig["\x02"+id] = struct{}{}
			}
			continue
		}
		if s != "" {
			s += "\x00" + id + "\x00" + owner
			if py {
				// Reordering bases changes method lookup even when
				// every individual import and target stays the same.
				s += "\x00" + strconv.Itoa(position)
			}
		}
		if !py && s != "" {
			// Keep the deriving type for interface dispatch and inherited
			// C# and Java calls so structureChanged can bound the affected edges.
			sig[derivedKey+s+"\x00"+d+"\x00"+m] = struct{}{}
			continue
		}
		sig[s+"\x00"+d+"\x00"+m] = struct{}{}
	}
	return sig, rows.Err()
}

const derivedKey = "\x01"

// structureChanged reports whether a reconcile must resolve fully, given the
// dirty files' extendsSigForPaths before and after: an `extends` edge of theirs
// changed, or a Python file appeared or went whose module a base elsewhere
// names (the unique-class fallback of resolvePythonModules) or anything names
// as pkg.X (its submodule rule) — which modules exist is no name the
// incremental resolve could scope by. A module nothing names yet, as a new one,
// stays incremental. A changed non-Python extends edge stays incremental too:
// derived returns its deriving classes' qualified names, whose methods the
// incremental resolve then re-scopes (see ResolveIncremental).
func (e *Engine) structureChanged(ctx context.Context, worktree string, before, after map[string]struct{}) (full bool, derived []string, err error) {
	var mods []string
	for _, d := range [][2]map[string]struct{}{{before, after}, {after, before}} {
		for k := range d[0] {
			if _, ok := d[1][k]; ok {
				continue
			}
			if qn, ok := strings.CutPrefix(k, derivedKey); ok {
				qn, _, _ = strings.Cut(qn, "\x00")
				derived = append(derived, qn)
				continue
			}
			path, ok := strings.CutPrefix(k, "\x00\x00")
			if !ok {
				return true, nil, nil
			}
			mods = append(mods, pyModuleNames(path)...)
		}
	}
	if len(mods) == 0 {
		return false, derived, nil
	}
	args := []any{worktree}
	for range 2 {
		for _, m := range mods {
			args = append(args, m)
		}
	}
	var named bool
	err = e.st.DB.QueryRowContext(ctx, `
SELECT EXISTS (SELECT 1 FROM edges e JOIN files f ON f.id = e.file_id
 WHERE f.worktree = ? AND f.language = 'python' AND e.kind <> 'calls' AND e.dst_recv <> ''
   AND ( (e.kind IN `+typeEdgeKinds+` AND e.dst_recv IN (`+placeholders(len(mods))+`))
         OR e.dst_recv || '.' || e.dst_name IN (`+placeholders(len(mods))+`) ))`, args...).Scan(&named)
	return named, derived, err
}

// placeholders returns "?,?,…" with n marks for a parametrized IN clause.
func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.Repeat("?,", n-1) + "?"
}

// insertValues runs stmt (a single-placeholder INSERT) once per value. The lists
// here are small (the names/paths of the handful of files touched by an edit), so
// a prepared loop is simpler than batching and not a bottleneck.
func insertValues(ctx context.Context, c store.Conn, stmt string, vals []string) error {
	if len(vals) == 0 {
		return nil
	}
	ps, err := c.PrepareContext(ctx, stmt)
	if err != nil {
		return err
	}
	defer func() { _ = ps.Close() }() // a statement close frees memory only; the transaction reports write errors
	for _, v := range vals {
		if _, err := ps.ExecContext(ctx, v); err != nil {
			return err
		}
	}
	return nil
}
