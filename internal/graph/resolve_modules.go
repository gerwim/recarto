package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// Resolve only module or package keys with a unique callable.
// An imported class retains the ordinary constructor confidence.
// An unconditional declaration that could have been replaced by a
// wildcard import is a low-confidence lead, never automatic evidence.
// Check the path independently of the export. An alternate file with no
// matching exports still makes the choice of module uncertain.
func importedCalls(table, from string) string {
	return `
INSERT OR IGNORE INTO ` + table + `(edge_id,dst_node_id,confidence,method)
SELECT mc.edge_id,ex.node_id,
       CASE WHEN cls.id IS NOT NULL THEN 0.45 WHEN ex.uncertain THEN 0.35 ELSE 0.95 END,
       CASE WHEN cls.id IS NOT NULL THEN 'ctor' WHEN src.language='go' THEN 'package' ELSE 'import' END
  FROM ` + from + `
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files src ON src.id=e.file_id
  CROSS JOIN module_paths p ON p.specifier=mc.specifier
  CROSS JOIN files dst ON dst.id=p.file_id AND dst.worktree=src.worktree
  CROSS JOIN module_exports ex ON ex.file_id=dst.id AND ex.name=mc.name
  LEFT JOIN nodes cls ON src.language='python' AND cls.id=ex.node_id AND cls.kind='class'
 WHERE src.worktree=?1
   AND (src.id<>dst.id OR src.language='go')
   AND (src.language<>'go' OR dst.path NOT GLOB '*_test.go' OR src.path GLOB '*_test.go')
   AND NOT EXISTS (SELECT 1 FROM ` + table + ` prior WHERE prior.edge_id=mc.edge_id)
   AND (src.language<>'go' OR NOT EXISTS (
       SELECT 1 FROM module_members blocked
       CROSS JOIN module_paths gp ON gp.file_id=blocked.file_id
       CROSS JOIN files def ON def.id=gp.file_id
       WHERE blocked.name=mc.name
         AND gp.specifier=substr(mc.specifier,1,length(mc.specifier)-length(mc.name))
         AND def.worktree=src.worktree))
   AND (mc.package_key='' OR NOT EXISTS (
       SELECT 1 FROM module_paths parent
       CROSS JOIN files pkg ON pkg.id=parent.file_id
       CROSS JOIN module_members attr ON attr.file_id=pkg.id
        WHERE parent.specifier=mc.package_key AND pkg.worktree=src.worktree
          AND attr.name IN ('*',substr(mc.specifier,length(mc.package_key)+2))))
   AND NOT EXISTS (
       SELECT 1 FROM module_paths alt
       CROSS JOIN files f ON f.id=alt.file_id
        WHERE alt.specifier=mc.specifier AND alt.file_id<>p.file_id AND f.worktree=src.worktree)`
}

// A named ES re-export binds the caller to a different file and
// possibly a different spelling. Even if that second module is missing
// or ambiguous, the local alias cannot identify a same-named function
// elsewhere. The full and incremental name fallbacks share this check.
const throughReexport = `
  CROSS JOIN module_paths entry ON entry.specifier=mc.specifier
  CROSS JOIN module_reexports r ON r.file_id=entry.file_id AND r.name=mc.name
  CROSS JOIN files relay ON relay.id=r.file_id AND relay.worktree=?1`

// Use the same limit for following exports and finding callers of an
// edited file. Check each path independently of its exports so a file
// without a matching export still makes the choice ambiguous.
const maxReexports = "4"
const uniqueRelay = `NOT EXISTS (
       SELECT 1 FROM module_paths alt CROSS JOIN files f ON f.id=alt.file_id
        WHERE alt.specifier=mc.specifier AND alt.file_id<>relay.id AND f.worktree=?1)`

func reexportedCalls(table, from string) string {
	return `
INSERT OR IGNORE INTO ` + table + `(edge_id,dst_node_id,confidence,method)
WITH RECURSIVE forwarded(edge_id,caller,previous,specifier,name,depth) AS (
  SELECT mc.edge_id,src.id,relay.id,r.specifier,r.target,1
    FROM ` + from + throughReexport + `
    CROSS JOIN edges e ON e.id=mc.edge_id
    CROSS JOIN files src ON src.id=e.file_id AND src.worktree=?1
   WHERE EXISTS (SELECT 1 FROM module_reexports) AND mc.specifier NOT GLOB '/*'
     AND src.id<>relay.id AND ` + uniqueRelay + `
     AND NOT EXISTS (SELECT 1 FROM ` + table + ` prior WHERE prior.edge_id=mc.edge_id)
  UNION ALL
  SELECT mc.edge_id,mc.caller,relay.id,r.specifier,r.target,mc.depth+1
    FROM forwarded mc` + throughReexport + `
   WHERE mc.depth<` + maxReexports + ` AND mc.caller<>relay.id AND mc.previous<>relay.id
     AND ` + uniqueRelay + `
)
SELECT mc.edge_id,ex.node_id,0.95,'import'
  FROM forwarded mc
  CROSS JOIN module_paths p ON p.specifier=mc.specifier
  CROSS JOIN module_exports ex ON ex.file_id=p.file_id AND ex.name=mc.name
  CROSS JOIN files dst ON dst.id=p.file_id AND dst.worktree=?1
 WHERE mc.previous<>dst.id AND mc.caller<>dst.id AND NOT ex.uncertain
   AND NOT EXISTS (
       SELECT 1 FROM module_paths alt CROSS JOIN files f ON f.id=alt.file_id
        WHERE alt.specifier=mc.specifier AND alt.file_id<>dst.id AND f.worktree=?1)`
}

const scopedImports = "_resolve_scope rs CROSS JOIN module_calls mc ON mc.edge_id=rs.edge_id"

var (
	allImportedCalls       = importedCalls("edge_candidates", "module_calls mc")
	changedImportedCalls   = importedCalls("_cand", scopedImports)
	allReexportedCalls     = reexportedCalls("edge_candidates", "module_calls mc")
	changedReexportedCalls = reexportedCalls("_cand", scopedImports)
)

// An explicit module receiver is not a class of the same name. The
// import can still lack a proven target (for example after a wildcard
// export). For a from-import the member might be a type, so apply this
// exclusion only when the submodule exists in the same checkout.
const moduleReceiverSQL = `(mc.package_key='' OR EXISTS(
   SELECT 1 FROM module_paths p CROSS JOIN files f ON f.id=p.file_id
    WHERE p.specifier=mc.specifier AND f.worktree=?1))`

// Do not guess a class for a module receiver or a global destination
// for a forwarded alias. Incremental resolution probes one call at a time.
func markModuleBindings(ctx context.Context, c store.Conn, worktree string, m *resolveMaps) error {
	return scan(ctx, c, `
SELECT mc.edge_id FROM module_calls mc
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files src ON src.id=e.file_id
 WHERE mc.specifier GLOB '/python.*' AND src.worktree=?1
   AND ((e.dst_recv='' AND mc.name<>e.dst_name) OR (e.dst_recv<>'' AND `+moduleReceiverSQL+`))
UNION ALL
SELECT mc.edge_id FROM module_calls mc`+throughReexport+`
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files src ON src.id=e.file_id
 WHERE EXISTS (SELECT 1 FROM module_reexports) AND mc.specifier NOT GLOB '/*'
   AND src.worktree=?1`, func(rows *sql.Rows) error {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		m.edges[id].imported = true
		return nil
	}, worktree)
}

type moduleSnapshot struct {
	keys    []string
	classes map[pythonExport]bool
}

// Include the module even if it has no class exports. An empty module
// at a second path can make a previously unique import ambiguous.
type pythonExport struct{ specifier, file, class string }

// A Go package key can change even when both the path and the symbol
// name stay the same. Read the actual keys before and after each edit,
// including competing declarations without an indexed node.
func moduleKeys(ctx context.Context, c store.Conn, worktree string, paths []string) (moduleSnapshot, error) {
	var snapshot moduleSnapshot
	if len(paths) == 0 {
		return snapshot, nil
	}
	args := make([]any, 1, len(paths)+1)
	args[0] = worktree
	for _, p := range paths {
		args = append(args, p)
	}
	seen := make(map[string]bool)
	snapshot.classes = make(map[pythonExport]bool)
	// Reconstruct full keys for compact Go package members only.
	err := scan(ctx, c, `SELECT p.specifier || coalesce(m.name, ''), f.id, coalesce(ex.node_id,'') FROM files f
 CROSS JOIN module_paths p ON p.file_id=f.id
 LEFT JOIN module_members m ON f.language='go' AND p.specifier GLOB '/go/*.' AND m.file_id=f.id
 LEFT JOIN module_exports ex ON f.language='python' AND ex.file_id=f.id
   AND EXISTS (SELECT 1 FROM nodes n WHERE n.id=ex.node_id AND n.kind='class')
 WHERE f.worktree=? AND f.path IN (`+placeholders(len(paths))+`)`, func(rows *sql.Rows) error {
		var row pythonExport
		if err := rows.Scan(&row.specifier, &row.file, &row.class); err != nil {
			return err
		}
		if strings.HasPrefix(row.specifier, "/python") {
			snapshot.classes[row] = true
		}
		if !seen[row.specifier] {
			seen[row.specifier] = true
			snapshot.keys = append(snapshot.keys, row.specifier)
		}
		return nil
	}, args...)
	return snapshot, err
}

// A caller's local name may not occur in the target at all. Revisit
// importers after export-only edits, deletion and new path collisions.
func scopeModuleCalls(ctx context.Context, c store.Conn, worktree string, dirty []string, old moduleSnapshot) error {
	current, err := moduleKeys(ctx, c, worktree, dirty)
	if err != nil {
		return err
	}
	keys := append(current.keys, old.keys...)
	if len(keys) == 0 {
		return nil
	}
	// A method-only change is already covered by name and hierarchy
	// invalidation. Revisit all imported receivers only if a module's
	// possible classes changed, including a new shadow or assignment.
	var changed []string
	for x := range current.classes {
		if !old.classes[x] {
			changed = append(changed, x.specifier)
		}
	}
	for x := range old.classes {
		if !current.classes[x] {
			changed = append(changed, x.specifier)
		}
	}
	types, err := json.Marshal(changed)
	if err != nil {
		return err
	}
	data, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
WITH RECURSIVE affected(specifier,name,depth) AS (
  SELECT value,NULL,0 FROM json_each(?1) WHERE value NOT GLOB '/*'
  UNION
  SELECT entry.specifier,r.name,a.depth+1 FROM affected a
  CROSS JOIN module_reexports r ON r.specifier=a.specifier AND (a.name IS NULL OR a.name=r.target)
  CROSS JOIN files relay ON relay.id=r.file_id AND relay.worktree=?2
  CROSS JOIN module_paths entry ON entry.file_id=r.file_id
  WHERE a.depth<`+maxReexports+`
)
  SELECT mc.edge_id FROM json_each(?1) keys
  CROSS JOIN module_calls mc ON mc.specifier=keys.value
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE f.worktree=?2
UNION ALL
  SELECT mc.edge_id FROM json_each(?1) keys
  CROSS JOIN module_calls mc ON mc.package_key=keys.value AND mc.package_key<>''
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE f.worktree=?2
UNION ALL
  SELECT e.id FROM json_each(?3) keys
  CROSS JOIN module_types t ON t.specifier=keys.value
  CROSS JOIN files f ON f.id=t.file_id AND f.worktree=?2
  CROSS JOIN edges e ON e.file_id=t.file_id AND e.kind='calls' AND e.dst_recv<>''
 WHERE EXISTS (SELECT 1 FROM type_bindings b WHERE b.file_id=e.file_id AND b.name=e.dst_recv
               AND b.type_name=t.local_name AND b.scope_start_byte<=e.start_byte AND e.start_byte<b.scope_end_byte)
UNION ALL
  SELECT mc.edge_id FROM affected a
  CROSS JOIN module_calls mc ON mc.specifier=a.specifier AND mc.name=a.name
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE f.worktree=?2
UNION ALL
  SELECT b.edge_id FROM affected a
  CROSS JOIN module_bases b ON b.specifier=a.specifier AND (a.name IS NULL OR a.name=b.namespace)
  CROSS JOIN edges e ON e.id=b.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE f.worktree=?2`, string(data), worktree, string(types))
	return err
}

// Refresh calls affected by module, receiver or base type metadata.
// When files also changed, the dirty calls have already been resolved.
// Interrupted upgrades and forced rebuilds go through full resolution.
func (e *Engine) resolveModuleRefresh(ctx context.Context, worktree string, changes indexChanges) error {
	// Cover unchanged importers of refreshed exports in the same family.
	// A package-only backfill need not revisit unrelated scripts.
	var keys []string
	if changes.modules&goPackages != 0 {
		keys = append(keys, `mc.specifier GLOB '/go/*'`)
	}
	if changes.modules&pythonModules != 0 {
		keys = append(keys, `mc.specifier GLOB '/python.*'`)
	}
	if changes.modules&scriptModules != 0 {
		keys = append(keys, `mc.specifier NOT GLOB '/*'`)
	}
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		if _, err := c.ExecContext(ctx, newCallScope); err != nil {
			return err
		}
		if changes.webBases {
			if err := resolveWebBases(ctx, c, worktree); err != nil {
				return err
			}
		}
		// A small Go subtree can upgrade alongside a much larger script
		// project. All Go methods are affected, even receivers in files
		// with no local declarations. Larger upgrades use full resolution.
		if changes.goMethods > 0 {
			if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
 SELECT e.id FROM files f CROSS JOIN edges e ON e.file_id=f.id
  WHERE f.worktree=? AND f.language='go' AND e.kind='calls'`, worktree); err != nil {
				return err
			}
		}
		if changes.rustMethods {
			// A Rust impl refresh can only narrow existing alternatives.
			if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
 SELECT e.id FROM files f CROSS JOIN edges e ON e.file_id=f.id
  WHERE f.worktree=? AND f.language='rust' AND e.kind='calls' AND e.dst_recv IN ('self','Self')
    AND EXISTS (SELECT 1 FROM edge_candidates ec WHERE ec.edge_id=e.id LIMIT 1 OFFSET 1)`, worktree); err != nil {
				return err
			}
		}
		if changes.modules&pythonModules != 0 {
			if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
 SELECT e.id FROM (SELECT DISTINCT file_id FROM module_types) t
  CROSS JOIN files f ON f.id=t.file_id AND f.worktree=?
  CROSS JOIN edges e ON e.file_id=t.file_id AND e.kind='calls' AND e.dst_recv<>''
 WHERE EXISTS (SELECT 1 FROM type_bindings b
               CROSS JOIN module_types mt ON mt.file_id=b.file_id AND mt.local_name=b.type_name
               WHERE b.file_id=e.file_id AND b.name=e.dst_recv
                 AND b.scope_start_byte<=e.start_byte AND e.start_byte<b.scope_end_byte)`, worktree); err != nil {
				return err
			}
		}
		if changes.pythonOrder || changes.modules&pythonModules != 0 {
			if err := scopePythonOrder(ctx, c, worktree); err != nil {
				return err
			}
		}
		// During an export-only refresh the importers are already
		// indexed. Only revisit calls that can reach a changed module.
		if len(changes.exports) > 0 && changes.modules&scriptModules == 0 {
			if err := scopeModuleCalls(ctx, c, worktree, nil, moduleSnapshot{keys: changes.exports}); err != nil {
				return err
			}
		}
		if len(keys) != 0 {
			if _, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
  SELECT mc.edge_id FROM module_calls mc
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE (`+strings.Join(keys, " OR ")+`) AND f.worktree=?`, worktree); err != nil {
				return err
			}
		}
		var anyCalls bool
		if err := c.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM _resolve_scope)`).Scan(&anyCalls); err != nil {
			return err
		}
		if !anyCalls {
			_, err := c.ExecContext(ctx, dropCallScope)
			return err
		}
		return finishCallScope(ctx, c, worktree)
	})
}

// No declarations moved during a metadata-only upgrade. The old targets
// still exist, so we can use them to find calls affected by a new base.
func resolveWebBases(ctx context.Context, c store.Conn, worktree string) error {
	if _, err := c.ExecContext(ctx, `
INSERT INTO _resolve_scope(edge_id)
 SELECT e.id FROM edges e CROSS JOIN files f ON f.id=e.file_id
  WHERE e.syntax IN ('qualified_type','module_base') AND f.worktree=?`, worktree); err != nil {
		return err
	}
	if _, err := c.ExecContext(ctx, `
DROP TABLE IF EXISTS _base_before;
CREATE TEMP TABLE _base_before AS
 SELECT e.id edge_id, coalesce(tf.path,'') tpath, coalesce(t.qualified_name,'') tname
   FROM _resolve_scope rs CROSS JOIN edges e ON e.id=rs.edge_id
   LEFT JOIN nodes t ON t.id=e.dst_node_id
   LEFT JOIN files tf ON tf.id=t.file_id`); err != nil {
		return err
	}
	if err := resolveReferences(ctx, c, worktree, `id IN (SELECT edge_id FROM _resolve_scope)`); err != nil {
		return err
	}
	if err := moveBases(ctx, c, worktree, nil); err != nil {
		return err
	}
	_, err := c.ExecContext(ctx, `DROP TABLE _base_before`)
	return err
}
