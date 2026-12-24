package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// Resolve only module or package keys with a unique, concrete function.
// An unconditional declaration that could have been replaced by a
// wildcard import is a low-confidence lead, never automatic evidence.
// Check the path independently of the export. An alternate file with no
// matching exports still makes the choice of module uncertain.
func importedCalls(table, from string) string {
	return `
INSERT OR IGNORE INTO ` + table + `(edge_id,dst_node_id,confidence,method)
SELECT mc.edge_id,ex.node_id,CASE WHEN ex.uncertain THEN 0.35 ELSE 0.95 END,
       CASE WHEN src.language='go' THEN 'package' ELSE 'import' END
  FROM ` + from + `
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files src ON src.id=e.file_id
  CROSS JOIN module_paths p ON p.specifier=mc.specifier
  CROSS JOIN files dst ON dst.id=p.file_id AND dst.worktree=src.worktree
  CROSS JOIN module_exports ex ON ex.file_id=dst.id AND ex.name=mc.name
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

var (
	allImportedCalls     = importedCalls("edge_candidates", "module_calls mc")
	changedImportedCalls = importedCalls("_cand", "_resolve_scope rs CROSS JOIN module_calls mc ON mc.edge_id=rs.edge_id")
)

// An explicit module receiver is not a class of the same name. The
// import can still lack a proven target (for example after a wildcard
// export). For a from-import the member might be a type, so apply this
// exclusion only when the submodule exists in the same checkout.
const moduleReceiverSQL = `(mc.package_key='' OR EXISTS(
   SELECT 1 FROM module_paths p CROSS JOIN files f ON f.id=p.file_id
    WHERE p.specifier=mc.specifier AND f.worktree=?1))`

// Mark receiver calls only. The corresponding incremental check in
// stratStatic probes a single call instead of scanning the import table.
func markModuleReceivers(ctx context.Context, c store.Conn, worktree string, m *resolveMaps) error {
	return scan(ctx, c, `
SELECT mc.edge_id FROM module_calls mc
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files src ON src.id=e.file_id
 WHERE mc.specifier GLOB '/python.*' AND e.dst_recv<>'' AND src.worktree=?1 AND `+moduleReceiverSQL, func(rows *sql.Rows) error {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		m.edges[id].imported = true
		return nil
	}, worktree)
}

// A Go package key can change even when both the path and the symbol
// name stay the same. Read the actual keys before and after each edit,
// including competing declarations without an indexed node.
func moduleKeys(ctx context.Context, c store.Conn, worktree string, paths []string) ([]string, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	args := make([]any, 1, len(paths)+1)
	args[0] = worktree
	for _, p := range paths {
		args = append(args, p)
	}
	var keys []string
	// Reconstruct full keys for compact Go package members only.
	err := scan(ctx, c, `SELECT p.specifier || coalesce(m.name, '') FROM files f
 CROSS JOIN module_paths p ON p.file_id=f.id
 LEFT JOIN module_members m ON f.language='go' AND p.specifier GLOB '/go/*.' AND m.file_id=f.id
 WHERE f.worktree=? AND f.path IN (`+placeholders(len(paths))+`)`, func(rows *sql.Rows) error {
		var key string
		if err := rows.Scan(&key); err != nil {
			return err
		}
		keys = append(keys, key)
		return nil
	}, args...)
	return keys, err
}

// A caller's local name may not occur in the target at all. Revisit
// importers after export-only edits, deletion and new path collisions.
func scopeModuleCalls(ctx context.Context, c store.Conn, worktree string, dirty, oldKeys []string) error {
	keys, err := moduleKeys(ctx, c, worktree, dirty)
	if err != nil {
		return err
	}
	keys = append(keys, oldKeys...)
	if len(keys) == 0 {
		return nil
	}
	data, err := json.Marshal(keys)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
  SELECT mc.edge_id FROM json_each(?) keys
  CROSS JOIN module_calls mc ON mc.specifier=keys.value
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE f.worktree=?2
UNION ALL
  SELECT mc.edge_id FROM json_each(?1) keys
  CROSS JOIN module_calls mc ON mc.package_key=keys.value AND mc.package_key<>''
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE f.worktree=?2`, string(data), worktree)
	return err
}

// With unchanged declarations and calls, only module bindings can change
// targets. Concurrent source changes, interrupted upgrades and forced
// rebuilds go through normal graph resolution instead.
func (e *Engine) resolveModuleRefresh(ctx context.Context, worktree string, families moduleFamilies) error {
	// Cover unchanged importers of refreshed exports in the same family.
	// A package-only backfill need not revisit unrelated scripts.
	var keys []string
	if families&goPackages != 0 {
		keys = append(keys, `mc.specifier GLOB '/go/*'`)
	}
	if families&pythonModules != 0 {
		keys = append(keys, `mc.specifier GLOB '/python.*'`)
	}
	if families&scriptModules != 0 {
		keys = append(keys, `mc.specifier NOT GLOB '/*'`)
	}
	if len(keys) == 0 {
		return nil
	}
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		if _, err := c.ExecContext(ctx, newCallScope); err != nil {
			return err
		}
		result, err := c.ExecContext(ctx, `
INSERT INTO _resolve_scope(edge_id)
  SELECT mc.edge_id FROM module_calls mc
  CROSS JOIN edges e ON e.id=mc.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE (`+strings.Join(keys, " OR ")+`) AND f.worktree=?`, worktree)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			_, err = c.ExecContext(ctx, dropCallScope)
			return err
		}
		return finishCallScope(ctx, c, worktree)
	})
}
