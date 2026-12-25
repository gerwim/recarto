package graph

import (
	"context"

	"github.com/gerwim/recarto/internal/store"
)

// resolveNonCallEdges binds non-call references within the language family.
func resolveNonCallEdges(ctx context.Context, c store.Conn, worktree string) error {
	return resolveReferences(ctx, c, worktree, `file_id IN (SELECT id FROM files WHERE worktree = ?)`, worktree)
}

// A closer definition can appear without removing the old one. Re-evaluate
// even previously resolved references, updating only changed targets. Leave
// structural contains edges (empty dst_name) intact. Python uses module
// lookup for qualified imports and bases.
func resolveReferences(ctx context.Context, c store.Conn, worktree, scope string, args ...any) error {
	if _, err := c.ExecContext(ctx, `
WITH php_names AS MATERIALIZED (`+phpNames+`), targets AS MATERIALIZED (
  SELECT id, CASE WHEN syntax='module_base' THEN (`+moduleBaseTarget+`)
                  WHEN syntax GLOB 'php_*' THEN (`+phpTarget+`)
                  ELSE (`+nonCallTarget+`) END AS target
    FROM edges
   WHERE dst_name <> '' AND kind <> 'calls'
     AND (kind NOT IN ('references','implements') OR file_id NOT IN (SELECT id FROM files WHERE language='graphql'))
     AND (kind <> 'imports' OR file_id NOT IN (SELECT id FROM files WHERE language='csharp'))
     AND (dst_recv = '' OR file_id NOT IN (SELECT id FROM files WHERE language = 'python'))
     AND `+scope+`
)
UPDATE edges SET dst_node_id = t.target FROM targets t
 WHERE edges.id = t.id AND edges.dst_node_id IS NOT t.target`, append([]any{worktree, worktree}, args...)...); err != nil {
		return err
	}
	if err := resolveGraphQL(ctx, c, worktree, scope, args...); err != nil {
		return err
	}
	if err := resolveCSharpImports(ctx, c, worktree, scope, args...); err != nil {
		return err
	}
	return resolvePythonModules(ctx, c, worktree, scope, args...)
}

// PHP permits a function and a class to share a name. Keep the two
// spaces distinct. A type name may denote only one class, interface,
// trait or enum, even when two files spell it with different ASCII case.
// Materialize this lookup only for queries with PHP references.
const phpNames = `
 SELECT lower(n.qualified_name) AS name, n.kind='function' AS fn, n.id, n.kind
 FROM files f CROSS JOIN nodes n ON n.file_id=f.id
 WHERE f.worktree=? AND f.language='php' AND n.kind IN ('class','interface','trait','enum','function')
 GROUP BY lower(n.qualified_name), n.kind='function' HAVING count(*)=1`

const phpTarget = `
 SELECT p.id FROM php_names p
 WHERE p.name=lower(edges.dst_recv) AND p.fn=(edges.syntax='php_function')
   AND CASE
     WHEN edges.syntax='php_const' THEN 0
     WHEN edges.kind='imports' THEN 1
     WHEN edges.syntax='php_trait' THEN p.kind='trait'
     WHEN edges.kind='implements' THEN p.kind='interface'
     WHEN edges.kind='annotates' THEN p.kind='class'
     ELSE p.kind IN ('class','interface') END`

// A C# namespace often has hundreds of declarations, one per file, and
// just as many using directives. Rank the locations once per distinct
// import in scope. This preserves the usual preference for the same file,
// then the same top-level directory, then stable source order.
func resolveCSharpImports(ctx context.Context, c store.Conn, worktree, scope string, args ...any) error {
	_, err := c.ExecContext(ctx, `
WITH imports AS MATERIALIZED (
  SELECT e.id, e.file_id, e.dst_name, substr(f.path, 1, instr(f.path, '/')) AS dir
    FROM (SELECT id, file_id, dst_name FROM edges WHERE kind='imports' AND `+scope+`) e
    JOIN files f ON f.id=e.file_id
   WHERE f.language='csharp'
), declarations AS (
  SELECT i.dst_name, n.id, n.file_id, n.start_byte, f.path, substr(f.path, 1, instr(f.path, '/')) AS dir
    FROM (SELECT DISTINCT dst_name FROM imports) i
    CROSS JOIN nodes n ON n.name=i.dst_name OR n.qualified_name=i.dst_name
    JOIN files f ON f.id=n.file_id
   WHERE f.worktree=? AND f.language='csharp'
     AND n.kind IN ('namespace','class','interface','struct','record','delegate','enum')
), ranked AS MATERIALIZED (
  SELECT *,
         row_number() OVER (PARTITION BY dst_name, file_id ORDER BY start_byte, id) AS in_file,
         row_number() OVER (PARTITION BY dst_name, dir ORDER BY path, start_byte, id) AS in_dir,
         row_number() OVER (PARTITION BY dst_name ORDER BY path, start_byte, id) AS anywhere
    FROM declarations
), targets AS MATERIALIZED (
  SELECT i.id, coalesce(local.id, nearby.id, other.id) AS target
    FROM imports i
    LEFT JOIN ranked local ON local.dst_name=i.dst_name AND local.file_id=i.file_id AND local.in_file=1
    LEFT JOIN ranked nearby ON nearby.dst_name=i.dst_name AND nearby.dir=i.dir AND nearby.in_dir=1
    LEFT JOIN ranked other ON other.dst_name=i.dst_name AND other.anywhere=1
)
UPDATE edges SET dst_node_id=t.target FROM targets t
 WHERE edges.id=t.id AND edges.dst_node_id IS NOT t.target`, append(args, worktree)...)
	return err
}

// These expressions use internal column names. A dotted type must match an
// exact, case-sensitive suffix on a segment boundary. SQL LIKE would treat
// underscores as wildcards and fold ASCII case in otherwise distinct names.
func qualifiedNameSQL(column, path, rooted string) string {
	return `(` + column + ` = ` + path + ` OR (` + rooted + ` = 0 AND
	          substr('.' || ` + column + `, -length('.' || ` + path + `)) = '.' || ` + path + `))`
}

// A construction or base reference can start at the namespace root and
// name a type without a namespace. Avoid adding a leading dot in that case.
func qualifiedTypeSQL(column, edge, name string) string {
	return qualifiedNameSQL(column, "coalesce(nullif("+edge+".dst_recv,'') || '.', '') || "+name, edge+".rooted")
}

// SQLite has no reverse search. Trim every non-dot character that occurs
// in the name from its right to locate the final segment for the index seek.
func leafSQL(column string) string {
	return `substr(` + column + `, length(rtrim(` + column + `, replace(` + column + `,'.',''))) + 1)`
}

// A class needs a runtime constructor in extends. Only implements and
// interface inheritance can name an interface as a base.
const webBaseKind = `(n.kind='class' OR (n.kind='interface' AND
  (edges.kind='implements' OR EXISTS (SELECT 1 FROM nodes child
     WHERE child.id=edges.src_node_id AND child.kind='interface'))))`

// Find either a direct namespace import or one explicit namespace
// export. A self re-export names the original file. Both module paths
// must be unique independently of their exports, even across extensions.
// A named TypeScript namespace uses the full exported member name.
const moduleBaseTarget = `
 SELECT n.id FROM module_bases b
 CROSS JOIN files src ON src.id=edges.file_id
 CROSS JOIN module_paths entry ON entry.specifier=b.specifier
 CROSS JOIN files relay ON relay.id=entry.file_id AND relay.worktree=src.worktree
 LEFT JOIN module_reexports r ON r.file_id=relay.id AND r.name=b.namespace
 CROSS JOIN module_paths p ON p.specifier=coalesce(r.specifier,b.specifier)
 CROSS JOIN files dst ON dst.id=p.file_id AND dst.worktree=src.worktree
 CROSS JOIN module_members t ON t.file_id=dst.id AND t.name=CASE
     WHEN b.namespace='' OR r.target='*' THEN edges.dst_name
     ELSE b.namespace||'.'||edges.dst_name END
 CROSS JOIN nodes n ON n.file_id=dst.id AND n.qualified_name=t.name
 WHERE b.edge_id=edges.id AND (r.target IS NULL OR r.target='*')
   AND ` + webBaseKind + ` AND n.local_end_byte=0 AND n.id IS NOT edges.src_node_id
   AND NOT EXISTS (SELECT 1 FROM module_paths a CROSS JOIN files f ON f.id=a.file_id
       WHERE a.specifier=b.specifier AND f.worktree=src.worktree AND f.id<>relay.id)
   AND NOT EXISTS (SELECT 1 FROM module_paths a CROSS JOIN files f ON f.id=a.file_id
       WHERE a.specifier=p.specifier AND f.worktree=src.worktree AND f.id<>dst.id)
 GROUP BY b.edge_id HAVING count(*)=1`

// Preserve both name index seeks. A qualified web base can match only
// the full path. A dynamic prefix has no statically known target.
const referenceName = `CASE WHEN edges.syntax='qualified_type'
                          THEN NULLIF(edges.dst_recv, '') || '.' || edges.dst_name
                          ELSE edges.dst_name END`

// Kotlin imports start at the package root. The display name of a
// default companion member omits Companion, even when an instance
// method on the same type has the same spelling.
const kotlinImport = `n.kind <> 'namespace'
  AND (f.language <> 'kotlin' OR n.kind <> 'method' OR n.dispatch IN ('object','companion'))
  AND edges.dst_recv = CASE WHEN n.dispatch='companion'
      THEN substr(n.qualified_name, 1, length(n.qualified_name) - length(n.name)) || 'Companion.' || n.name
      ELSE n.qualified_name END`

// nonCallTarget picks a non-call edge's target (the worktree is its one bound
// parameter): a node named dst_name in the edge's language family, preferring
// the edge's own file, its top-level directory, then a stable order. An extends
// edge never targets its own class. Python imports and bases that name their
// module in dst_recv are handled by resolvePythonModules;
// the rest of Python's imports name a module (`import json`), which is no node,
// and its bases only a class (`class L(list)` is not BaseFinder.list).
//
// Pin the lookup order. Without planner statistics the alternative is to
// enumerate every file and every node once per reference. Start with the
// source language, seek on the two name indexes, then check target files.
var nonCallTarget = `
  SELECT n.id
    FROM files ef
    CROSS JOIN nodes n
    CROSS JOIN files f ON f.id = n.file_id
   WHERE ef.id = edges.file_id AND f.worktree = ?
     AND (n.name = ` + referenceName + ` OR n.qualified_name = ` + referenceName + `
          OR (edges.kind = 'annotates' AND ef.language = 'csharp' AND n.name = edges.dst_name || 'Attribute'))
     AND (n.local_end_byte = 0 OR (n.file_id = edges.file_id
          AND edges.start_byte >= n.local_start_byte AND edges.start_byte < n.local_end_byte))
     AND ` + familySQL("ef.language", "f.language") + `
     AND NOT (edges.kind IN ` + typeEdgeKinds + ` AND (n.id IS edges.src_node_id
              OR n.kind NOT IN ('class','interface','struct','record','trait','type','enum')))
     AND (edges.syntax <> 'qualified_type' OR ` + webBaseKind + `)
     AND (edges.syntax <> 'kotlin_import' OR (` + kotlinImport + `))
     AND (ef.language <> 'rust' OR CASE edges.kind
          WHEN 'imports' THEN n.kind NOT IN ('impl','method')
          WHEN 'extends' THEN n.kind='trait'
          WHEN 'references' THEN CASE edges.syntax
               WHEN 'macro' THEN n.kind='macro' AND n.dispatch=''
               WHEN 'negative_impl' THEN n.kind='trait'
               ELSE 1 END
          WHEN 'annotates' THEN CASE WHEN edges.syntax='derive' THEN n.kind='trait' OR n.dispatch='derive'
                                    ELSE n.dispatch='attribute' END
          ELSE 1 END)
     AND (edges.kind <> 'annotates' OR CASE ef.language
          WHEN 'csharp' THEN n.kind = 'class'
          WHEN 'php' THEN n.kind = 'class'
          WHEN 'java' THEN n.kind IN ('interface','class')
          WHEN 'kotlin' THEN n.kind IN ('interface','class')
          WHEN 'scala' THEN n.kind IN ('interface','class')
          ELSE 1 END)
     AND (ef.language <> 'java' OR edges.dst_recv='' OR ` + qualifiedTypeSQL("n.qualified_name", "edges", "n.name") + `)
     AND (ef.language <> 'ruby' OR edges.kind <> 'extends' OR ` + qualifiedTypeSQL("n.qualified_name", "edges", "n.name") + `)
     AND (ef.language <> 'csharp' OR edges.kind NOT IN ('extends','annotates') OR ` + qualifiedTypeSQL("n.qualified_name", "edges", "n.name") + `)
     AND NOT (ef.language = 'python' AND (edges.kind = 'imports' OR (edges.kind = 'extends' AND n.kind <> 'class')))
   ORDER BY
     CASE WHEN ef.language='csharp' AND edges.kind='annotates' AND n.name <> edges.dst_name THEN 0 ELSE 1 END,
     CASE WHEN f.id = edges.file_id THEN 0 ELSE 1 END,
     -- same top-level directory next. instr(path,'/')=0 for a root-level file, and
     -- substr(s,1,0)='' in SQLite, so two root-level files compare equal here —
     -- correct "same directory" semantics.
     CASE WHEN substr(f.path,1,instr(f.path,'/')) = substr(ef.path,1,instr(ef.path,'/'))
          THEN 0 ELSE 1 END,
     -- Stable tiebreak (see the call-edge denormalize): reproducible across indexes.
     f.path, n.start_byte, n.id
   LIMIT 1`
