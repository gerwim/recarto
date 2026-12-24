package graph

import (
	"context"
	"database/sql"
	pathpkg "path"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// buildPyModules (re)creates the py_mod temp table resolvePythonModules reads:
// the module names a Python file of the worktree answers to — its dotted path
// and each dotted suffix, so an import from under a source root (flask.app, for
// src/flask/app.py) finds it too; a package's is its __init__.py — that named
// holds, or holds a package of. "Is file f module m, or under package m?" is a
// seek on f's few names; "the files of module m" one on the module index.
func buildPyModules(ctx context.Context, c store.Conn, worktree string, named map[string]bool) error {
	for _, ddl := range []string{
		`DROP TABLE IF EXISTS py_mod`,
		`CREATE TEMP TABLE py_mod (file_id TEXT NOT NULL, module TEXT NOT NULL, PRIMARY KEY (file_id, module)) WITHOUT ROWID`,
		`CREATE INDEX py_mod_module ON py_mod(module)`,
	} {
		if _, err := c.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	type pyFile struct{ id, path string }
	var files []pyFile
	if err := scan(ctx, c, `SELECT id, path FROM files WHERE worktree = ? AND language = 'python'`,
		func(rows *sql.Rows) error {
			var f pyFile
			if err := rows.Scan(&f.id, &f.path); err != nil {
				return err
			}
			files = append(files, f)
			return nil
		}, worktree); err != nil {
		return err
	}
	stmt, err := c.PrepareContext(ctx, `INSERT OR IGNORE INTO py_mod(file_id, module) VALUES (?,?)`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }() // a statement close frees memory only; the transaction reports write errors
	for _, f := range files {
		for _, m := range pyModuleNames(f.path) {
			if !pyNamed(named, m) {
				continue
			}
			if _, err := stmt.ExecContext(ctx, f.id, m); err != nil {
				return err
			}
		}
	}
	return nil
}

// pyNamed reports whether named holds module m or a package of it.
func pyNamed(named map[string]bool, m string) bool {
	for i := range len(m) {
		if m[i] == '.' && named[m[:i]] {
			return true
		}
	}
	return named[m]
}

// pyModuleNames lists the module names a Python file answers to: its dotted
// path and each dotted suffix (see buildPyModules).
func pyModuleNames(path string) []string {
	stem := strings.TrimSuffix(path, pathpkg.Ext(path))
	segs := strings.Split(strings.TrimSuffix(stem, "/__init__"), "/")
	names := make([]string, len(segs))
	for i := range segs {
		names[i] = strings.Join(segs[i:], ".")
	}
	return names
}

// resolvePythonModules resolves the Python imports and bases that name their
// module (dst_recv) — `from m import X`, `class C(m.X)` — within that module: a
// module-level X (never a method: `from django import forms` is no
// InlineAdminFormSet.forms) in m.py, else in a file of package m/ (a star
// re-export) unless m.X is a submodule (`from django.contrib import messages` is
// no context_processors.messages), possibly under a source root, never in the
// importing file; otherwise not at all (wsgiref's ServerHandler is not the
// worktree's). Candidates are ranked once per (module, name), not per edge:
// Django has 2.4k `models.Model` bases.
//
// If m is in the worktree without X, it re-exports X (`from .base import X` in
// an __init__, or a module importing it for its users): an import then takes
// the target of m's own import of X, itself resolved by module — twice, to
// follow a re-export of a re-export — while a variable m re-exports
// (django.urls' path) stays unresolved, being no symbol. A base takes the one
// module-level Python class X outside its file, if there is exactly one — a
// wrong class would mislead every call it inherits, at full confidence — and
// does not follow import edges: that would make its inherited calls depend on
// another file's imports, which neither the incremental resolver's names nor
// its full-resolve triggers track (which modules exist, they do: see
// structureChanged). scope selects the edges, which are derived in the py_edges
// temp table and written back where their target changes: a full Resolve
// re-derives thousands, and rewriting the unchanged ones would crowd the page
// cache (it slowed Django's name fallback by 0.9s).
func resolvePythonModules(ctx context.Context, c store.Conn, worktree, scope string, scopeArgs ...any) error {
	for _, ddl := range []string{
		`DROP TABLE IF EXISTS py_edges`, `DROP TABLE IF EXISTS py_pairs`, `DROP TABLE IF EXISTS py_ranked`,
		`CREATE TEMP TABLE py_edges (id TEXT PRIMARY KEY, kind TEXT, dst_recv TEXT, dst_name TEXT, file_id TEXT, bound TEXT, target TEXT)`,
	} {
		if _, err := c.ExecContext(ctx, ddl); err != nil {
			return err
		}
	}
	if _, err := c.ExecContext(ctx, `
INSERT INTO py_edges (id, kind, dst_recv, dst_name, file_id, bound)
SELECT id, kind, dst_recv, dst_name, file_id, dst_node_id FROM edges
 WHERE dst_recv <> '' AND kind <> 'calls'
   AND file_id IN (SELECT id FROM files WHERE language = 'python') AND `+scope, scopeArgs...); err != nil {
		return err
	}
	// The (module, name) pairs to resolve, which decide the modules that matter:
	// those they name, and (as pkg.X) may name. An edit of no Python file has none.
	if _, err := c.ExecContext(ctx, `CREATE TEMP TABLE py_pairs AS SELECT DISTINCT dst_recv, dst_name FROM py_edges`); err != nil {
		return err
	}
	named := map[string]bool{}
	if err := scan(ctx, c, `SELECT dst_recv, dst_name FROM py_pairs`, func(rows *sql.Rows) error {
		var recv, name string
		if err := rows.Scan(&recv, &name); err != nil {
			return err
		}
		named[recv], named[recv+"."+name] = true, true
		return nil
	}); err != nil {
		return err
	}
	if len(named) > 0 {
		if err := derivePythonModules(ctx, c, worktree, named); err != nil {
			return err
		}
		for _, stmt := range []string{
			`DELETE FROM py_edges WHERE target IS bound`,
			`UPDATE edges SET dst_node_id = (SELECT target FROM py_edges pe WHERE pe.id = edges.id)
			  WHERE id IN (SELECT id FROM py_edges)`,
		} {
			if _, err := c.ExecContext(ctx, stmt); err != nil {
				return err
			}
		}
	}
	for _, t := range []string{"py_edges", "py_pairs", "py_ranked", "py_mod"} {
		if _, err := c.ExecContext(ctx, `DROP TABLE IF EXISTS `+t); err != nil {
			return err
		}
	}
	return nil
}

// derivePythonModules sets py_edges.target by the rules of resolvePythonModules,
// over the modules named holds.
func derivePythonModules(ctx context.Context, c store.Conn, worktree string, named map[string]bool) error {
	if err := buildPyModules(ctx, c, worktree, named); err != nil {
		return err
	}
	if _, err := c.ExecContext(ctx, `
CREATE TEMP TABLE py_ranked AS
SELECT p.dst_recv, p.dst_name, n.id AS node_id, n.file_id, f.path, n.start_byte,
       MIN(pm.module <> p.dst_recv) AS submodule
  FROM py_pairs p
  JOIN nodes n ON n.name = p.dst_name AND n.parent_name = ''
  JOIN py_mod pm ON pm.file_id = n.file_id
       AND (pm.module = p.dst_recv
            OR (pm.module BETWEEN p.dst_recv || '.' AND p.dst_recv || '/'
                AND NOT EXISTS (SELECT 1 FROM py_mod sm WHERE sm.module = p.dst_recv || '.' || p.dst_name)))
  JOIN files f ON f.id = n.file_id
 GROUP BY p.dst_recv, p.dst_name, n.id`); err != nil {
		return err
	}
	if _, err := c.ExecContext(ctx, `CREATE INDEX py_ranked_key ON py_ranked(dst_recv, dst_name)`); err != nil {
		return err
	}
	if _, err := c.ExecContext(ctx, `
UPDATE py_edges SET target = (
  SELECT r.node_id FROM py_ranked r
   WHERE r.dst_recv = py_edges.dst_recv AND r.dst_name = py_edges.dst_name AND r.file_id <> py_edges.file_id
   ORDER BY r.submodule, r.path, r.start_byte, r.node_id
   LIMIT 1)`); err != nil {
		return err
	}
	// Re-exports: m's own import of X, as just derived when it is one of py_edges,
	// else as bound. Only a module of the worktree re-exports: `from typing
	// import Any` follows none.
	const imports = `
WITH pending AS MATERIALIZED (
  SELECT DISTINCT dst_recv, dst_name FROM py_edges
   WHERE target IS NULL AND kind = 'imports'
     AND EXISTS (SELECT 1 FROM py_mod pm WHERE pm.module = py_edges.dst_recv)
), via AS MATERIALIZED (
  SELECT p.dst_recv, p.dst_name, (
    SELECT CASE WHEN pe.id IS NULL THEN re.dst_node_id ELSE pe.target END
      FROM py_mod pm
      CROSS JOIN edges re ON re.file_id = pm.file_id
      LEFT JOIN py_edges pe ON pe.id = re.id
      JOIN files mf ON mf.id = pm.file_id
     WHERE pm.module = p.dst_recv AND re.kind = 'imports' AND re.dst_name = p.dst_name
       AND CASE WHEN pe.id IS NULL THEN re.dst_node_id ELSE pe.target END IS NOT NULL
     ORDER BY mf.path
     LIMIT 1) AS target
    FROM pending p
)
UPDATE py_edges SET target = v.target
  FROM via v
 WHERE v.target IS NOT NULL AND v.dst_recv = py_edges.dst_recv AND v.dst_name = py_edges.dst_name
   AND py_edges.target IS NULL AND py_edges.kind = 'imports'`
	for range 2 {
		if _, err := c.ExecContext(ctx, imports); err != nil {
			return err
		}
	}
	_, err := c.ExecContext(ctx, `
UPDATE py_edges SET target = (
  SELECT MIN(n.id)
    FROM nodes n
    JOIN files f ON f.id = n.file_id
   WHERE f.worktree = ? AND f.language = 'python' AND f.id <> py_edges.file_id
     AND n.name = py_edges.dst_name AND n.kind = 'class' AND n.parent_name = ''
  HAVING COUNT(*) = 1)
WHERE target IS NULL AND kind = 'extends'
  AND EXISTS (SELECT 1 FROM py_mod pm WHERE pm.module = py_edges.dst_recv)`, worktree)
	return err
}

// An explicit type import narrows ordinary typed, inherited and possible
// subclass calls to one class. Require a unique local module independently
// of its exports. An alias can have a different name from the class.
// A non-null empty ID disables name-based guesses when two local
// modules compete or an alias loses its target. The spelling of that
// alias is never evidence for a class of the same name elsewhere.
func bindPythonTypes(ctx context.Context, c store.Conn, worktree string) error {
	_, err := c.ExecContext(ctx, `
WITH bound AS MATERIALIZED (
  SELECT t.file_id,t.local_name,t.name, coalesce((
      SELECT CASE WHEN EXISTS (
           SELECT 1 FROM module_paths alt CROSS JOIN files f ON f.id=alt.file_id
           WHERE alt.specifier=t.specifier AND alt.file_id<>dst.id AND f.worktree=?1)
           THEN '' ELSE cls.id END
        FROM module_paths p
        CROSS JOIN files dst ON dst.id=p.file_id AND dst.worktree=?1
        CROSS JOIN module_exports ex ON ex.file_id=dst.id AND ex.name=t.name AND NOT ex.uncertain
        CROSS JOIN nodes cls ON cls.id=ex.node_id AND cls.kind='class'
       WHERE p.specifier=t.specifier AND src.id<>dst.id
    ),CASE WHEN t.local_name<>t.name THEN '' END) AS id
   FROM module_types t
   CROSS JOIN files src ON src.id=t.file_id AND src.worktree=?1
)
UPDATE recv_types AS rt SET python_class=b.id,type_name=b.name
 FROM bound b
 WHERE rt.ef_language='python' AND rt.file_id=b.file_id AND rt.type_name=b.local_name
   AND NOT rt.local_class AND b.id IS NOT NULL`, worktree)
	return err
}
