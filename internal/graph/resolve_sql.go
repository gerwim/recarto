package graph

import "strconv"

// callStrategies defines the incremental SQL passes in priority order.
// scopeStrategy restricts these to affected edges. Full indexes use the
// in-memory declaration maps and a shared recv_types table to avoid
// repeated whole-graph scans. TestFixtureResolutionParity compares them.
var callStrategies = []string{
	stratLocal,
	stratSelf,
	stratTypedReceiver,
	stratInherited,
	stratStatic,
	stratInterface,
	stratNameFallback,
	stratImplicitCtor,
}

// stratImplicitCtor (S6) links a remaining construction to its type, e.g.
// a positional record with an implicit constructor. Explicit constructor
// definitions and callable matches have already taken precedence.
var stratImplicitCtor = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.45, 'ctor'
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
       AND ed.kind = 'calls' AND ed.dst_name <> ''
  CROSS JOIN nodes m ON m.kind IN ('class','record','struct') AND m.name = ed.dst_name
  JOIN files mf ON mf.id = m.file_id
 WHERE ef.worktree = ? AND mf.worktree = ?
   AND ` + sameFamilySQL + `
   AND ` + ctorCallSite + `
   AND (ef.language <> 'csharp' OR ed.dst_recv = '' OR ` + qualifiedSuffixSQL("m.qualified_name", "ed.dst_recv || '.' || ed.dst_name") + `)
   AND NOT EXISTS (SELECT 1 FROM edge_candidates ec0 WHERE ec0.edge_id = ed.id)`

// In languages with explicit construction, only new expressions get
// this fallback. Python mod.Cls(), Rust m::Point(..) and Go pkg.T(x) may
// construct through a receiver without a keyword.
var explicitConstruction = append([]string{"csharp", "java", "php", "bash", "lua", "c", "objc", "ruby", "powershell"}, webLanguages...)
var ctorCallSite = `ed.syntax NOT IN ('member','type_hint') AND (ed.syntax = 'new' OR ef.language NOT IN ` + languageListSQL(explicitConstruction) + `)`

// Seek by method name and declaring type, then confirm containment. Walking
// every member of every implementation is expensive for large interfaces.
// method is an internal SQL column name shared by both resolution paths.
func implementationMethods(method string) string {
	return `CROSS JOIN nodes impl ON impl.id = ext.src_node_id
  CROSS JOIN nodes m ON m.name = ` + method + `
       AND m.parent_name = ` + leafSQL("impl.name") + `
       AND m.file_id = impl.file_id AND m.kind = 'method' AND m.dispatch <> 'static'
  CROSS JOIN edges cm ON cm.kind = 'contains' AND cm.src_node_id = impl.id AND cm.dst_node_id = m.id`
}

// stratInterface (S4, C#/Rust/Python): the receiver's bound type T is an interface, base
// class or trait; expand to <method> on each implementing/deriving type (a Rust
// impl block), found via the extends edges (X extends/implements T) and X's
// contained methods, in the call's language family (a C# T is never a Python
// call's). Confidence 0.5 — a set of possible dispatch targets. Go interfaces are structural (no
// extends edge), so this yields nothing for Go (intended: Go stays S5).
var stratInterface = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.5, 'iface'
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
       AND ed.kind = 'calls' AND ed.dst_recv <> '' AND ed.syntax <> 'new'
  CROSS JOIN type_bindings tb ON ` + receiverInScope + `
  CROSS JOIN nodes iface ON iface.name = ` + leafSQL("tb.type_name") + `
       AND iface.kind IN ('interface','class','trait')
       AND ` + qualifiedSuffixSQL("iface.qualified_name", "tb.type_name") + `
  CROSS JOIN edges ext ON ext.kind IN ` + typeEdgeKinds + ` AND ext.dst_node_id = iface.id
  ` + implementationMethods("ed.dst_name") + `
       AND (ed.syntax <> 'member' OR m.dispatch <> 'associated')
  JOIN files mf  ON mf.id = m.file_id
 WHERE ef.worktree = ? AND mf.worktree = ?
   AND ` + sameFamilySQL + `
   -- Python: a class the call's own file declares shadows same-named ones elsewhere
   AND NOT ( ef.language = 'python' AND iface.file_id <> ed.file_id
             AND EXISTS (SELECT 1 FROM nodes lc WHERE lc.file_id = ed.file_id AND lc.kind = 'class' AND lc.name = iface.name) )`

// The full resolver shares a deduplicated receiver table across S2, S2b
// and S4. Only the target worktree needs binding here. The incremental
// forms join scoped calls to type_bindings directly.
var stratTypedReceiverShared = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT rt.edge_id, m.id, 0.9, 'typed'
  FROM recv_types rt
  CROSS JOIN nodes m ON m.name = rt.dst_name
       AND m.parent_name = ` + leafSQL("rt.type_name") + `
       AND m.kind IN ('method','property','function') AND m.dispatch <> 'static' AND m.local_end_byte = 0
       AND (rt.syntax <> 'member' OR (m.kind = 'method' AND m.dispatch <> 'associated'))
       AND ` + qualifiedSuffixSQL("m.qualified_name", "rt.type_name || '.' || rt.dst_name") + `
  JOIN files mf ON mf.id = m.file_id
 WHERE mf.worktree = ?
   AND ` + familySQL("rt.ef_language", "mf.language") + `
   -- Python: a class the call's own file declares shadows same-named ones elsewhere
   AND NOT ( rt.local_class AND m.file_id <> rt.file_id )`

var stratInterfaceShared = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT rt.edge_id, m.id, 0.5, 'iface'
  FROM recv_types rt
  CROSS JOIN nodes iface ON iface.name = ` + leafSQL("rt.type_name") + `
       AND iface.kind IN ('interface','class','trait')
       AND ` + qualifiedSuffixSQL("iface.qualified_name", "rt.type_name") + `
  CROSS JOIN edges ext ON ext.kind IN ` + typeEdgeKinds + ` AND ext.dst_node_id = iface.id
  ` + implementationMethods("rt.dst_name") + `
       AND (rt.syntax <> 'member' OR m.dispatch <> 'associated')
  JOIN files mf  ON mf.id = m.file_id
 WHERE mf.worktree = ?
   AND ` + familySQL("rt.ef_language", "mf.language") + `
   -- Python: a class the call's own file declares shadows same-named ones elsewhere
   AND NOT ( rt.local_class AND iface.file_id <> rt.file_id )`

// A C# call on this, including an implicit this, can use a base method
// after local and sibling lookup have failed. Explicit base always starts
// in the parent, including inside an override with the same name.
const inheritedSelfCall = `(ed.dst_recv = 'base' OR
    (ed.dst_recv IN ('','this') AND NOT EXISTS (
      SELECT 1 FROM edge_candidates ec WHERE ec.edge_id = ed.id)))`

// S2b resolves inherited methods on Python and C# receivers. A bound type
// without a direct match can use the nearest declaration in its ancestry.
// Explicit super().m() and base.M() start one level above the enclosing
// class. Python also permits lookup on a class named by the receiver.
// Full resolve reuses recv_types. Incremental resolve binds inline.
const stratInherited = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
WITH RECURSIVE calls AS MATERIALIZED (
  SELECT ed.id AS edge_id, ed.dst_name, ed.dst_recv, ed.file_id, ed.start_byte, ef.language
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
       AND ed.kind = 'calls' AND ed.syntax <> 'new'
 WHERE ef.worktree = ? AND (
       (ef.language = 'python' AND ed.dst_recv <> '') OR
       (ef.language = 'csharp' AND (ed.dst_recv NOT IN ('','this') OR ` + inheritedSelfCall + `)))
), recv AS MATERIALIZED (
  SELECT ed.edge_id, ed.dst_name, ed.file_id, tb.type_name
    FROM calls ed
    CROSS JOIN type_bindings tb ON ` + receiverInScope + `
   WHERE ed.language = 'python' OR NOT EXISTS (SELECT 1 FROM edge_candidates ec WHERE ec.edge_id = ed.edge_id)
  UNION
  SELECT edge_id, dst_name, file_id, dst_recv FROM calls WHERE language = 'python' AND dst_recv GLOB '[A-Z]*'` + stratInheritedTail

const stratInheritedShared = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
WITH RECURSIVE calls AS MATERIALIZED (
  SELECT ed.id AS edge_id, ed.dst_name, ed.dst_recv, ed.file_id, ed.start_byte, ef.language
    FROM files ef JOIN edges ed ON ed.file_id = ef.id
   WHERE ef.worktree = ? AND ed.kind = 'calls' AND ed.syntax <> 'new'
     AND ((ef.language = 'python' AND (ed.dst_recv GLOB '[A-Z]*' OR ed.dst_recv = 'super()'))
       OR (ef.language = 'csharp' AND ` + inheritedSelfCall + `))
), recv AS MATERIALIZED (
  SELECT edge_id, dst_name, file_id, type_name FROM recv_types rt
   WHERE ef_language = 'python'
      OR (ef_language = 'csharp' AND NOT EXISTS (SELECT 1 FROM edge_candidates ec WHERE ec.edge_id = rt.edge_id))
  UNION
  SELECT edge_id, dst_name, file_id, dst_recv FROM calls WHERE language = 'python' AND dst_recv GLOB '[A-Z]*'` + stratInheritedTail

// stratInheritedTail is S2b after calls (with each caller's span) and
// recv(edge_id, dst_name, file_id, type_name): the classes each type names (the
// call file's own, else all), the class each super() call is written in, their
// ancestors, and per class and method name the nearest declaration at or above
// the floor (0, or 1 for super(), which skips the class itself). Each step runs
// once per distinct class or name, not per call: a test class's thousand
// self.assert*() calls climb its hierarchy once.
const stratInheritedTail = `
), supers AS MATERIALIZED (
  SELECT edge_id, dst_name, root_id FROM (
    SELECT c.edge_id, c.dst_name, k.id AS root_id,
           ROW_NUMBER() OVER (PARTITION BY c.edge_id ORDER BY k.end_byte - k.start_byte) AS innermost
      FROM calls c
      CROSS JOIN nodes k ON k.file_id = c.file_id AND k.kind IN ('class','record')
           AND k.start_byte <= c.start_byte AND c.start_byte < k.end_byte
     WHERE (c.language = 'python' AND c.dst_recv = 'super()')
        OR (c.language = 'csharp' AND c.dst_recv IN ('base','','this')))
   WHERE innermost = 1
), pairs AS MATERIALIZED (
  SELECT DISTINCT type_name, file_id,
         substr(type_name, length(rtrim(type_name, replace(type_name,'.',''))) + 1) AS leaf
    FROM recv
), local AS MATERIALIZED (
  SELECT p.type_name, p.file_id, t.id AS root_id
    FROM pairs p
    CROSS JOIN nodes t ON t.file_id = p.file_id AND t.name = p.type_name AND t.kind IN ('class','record','interface')
), roots AS MATERIALIZED (
  SELECT type_name, file_id, root_id FROM local
  UNION ALL
  SELECT p.type_name, p.file_id, t.id
    FROM pairs p
    JOIN files pf ON pf.id = p.file_id
    CROSS JOIN nodes t ON t.name = p.leaf AND t.kind IN ('class','record','interface')
         AND (p.leaf = p.type_name OR t.qualified_name = p.type_name)
    JOIN files tf ON tf.id = t.file_id AND tf.language = pf.language AND tf.worktree = pf.worktree
   WHERE NOT EXISTS (SELECT 1 FROM local l WHERE l.type_name = p.type_name AND l.file_id = p.file_id)
), anc(root_id, node_id, depth) AS (
  SELECT root_id, root_id, 0 FROM (SELECT root_id FROM roots UNION SELECT root_id FROM supers)
  UNION
  SELECT anc.root_id, ext.dst_node_id, anc.depth + 1
    FROM anc
    CROSS JOIN edges ext ON ext.src_node_id = anc.node_id AND ext.kind = 'extends'
   WHERE ext.dst_node_id IS NOT NULL AND anc.depth < 8
), asks AS MATERIALIZED (
  SELECT DISTINCT ro.root_id, r.dst_name, 0 AS floor
    FROM recv r
    CROSS JOIN roots ro ON ro.type_name = r.type_name AND ro.file_id = r.file_id
  UNION
  SELECT DISTINCT root_id, dst_name, 1 FROM supers
), found AS MATERIALIZED (
  SELECT a.root_id, a.dst_name, a.floor, m.id AS dst_node_id, anc.depth,
         MIN(anc.depth) OVER (PARTITION BY a.root_id, a.dst_name, a.floor) AS nearest
    FROM asks a
    CROSS JOIN anc ON anc.root_id = a.root_id AND anc.depth >= a.floor
    CROSS JOIN nodes cls ON cls.id = anc.node_id
    CROSS JOIN nodes m ON m.name = a.dst_name AND m.parent_name = cls.name AND m.kind = 'method' AND m.dispatch <> 'static'
    CROSS JOIN edges cm ON cm.dst_node_id = m.id AND cm.kind = 'contains' AND cm.src_node_id = anc.node_id
    JOIN files mf ON mf.id = m.file_id
   WHERE mf.worktree = ?
     -- C# base calls and class receivers cannot dispatch directly to
     -- interface declarations. An interface can inherit another interface.
     AND (cls.kind <> 'interface' OR EXISTS (
          SELECT 1 FROM nodes root WHERE root.id = a.root_id AND root.kind = 'interface'))
)
SELECT r.edge_id, f.dst_node_id, 0.9, 'typed'
  FROM recv r
  CROSS JOIN roots ro ON ro.type_name = r.type_name AND ro.file_id = r.file_id
  CROSS JOIN found f ON f.root_id = ro.root_id AND f.dst_name = r.dst_name AND f.floor = 0
 WHERE f.depth = f.nearest AND f.depth > 0
UNION ALL
SELECT s.edge_id, f.dst_node_id, 0.9, 'typed'
  FROM supers s
  CROSS JOIN found f ON f.root_id = s.root_id AND f.dst_name = s.dst_name AND f.floor = 1
 WHERE f.depth = f.nearest`

// stratStatic (S3): the receiver token is itself a type name T (Foo.Create());
// bind to T.<method>. Confidence 0.9. A receiver that is a variable (no matching
// type-qualified node) simply yields no rows here.
// The join order is fully pinned with CROSS JOIN, driving from the worktree's
// files into their call edges (via idx_edges_file) and only then to same-name
// nodes. Without this the SQLite planner flips, at large repo scale, to building
// an AUTOMATIC transient index over all edges and driving from every node — a
// catastrophic plan (≈250x slower) that the pinned order avoids. Inner joins are
// commutative, so pinning changes only the plan, never the result.
var stratStatic = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.9, 'static'
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
       AND ed.kind = 'calls' AND ed.dst_recv <> '' AND ed.syntax NOT IN ('new','member')
  -- Seek on idx_nodes_name_parent, then check the full receiver suffix.
  CROSS JOIN nodes m ON m.name = ed.dst_name
       AND m.parent_name = ` + leafSQL("ed.dst_recv") + `
       AND (m.kind IN ('method','property','function') OR (ef.language = 'dart' AND m.kind = 'constructor'))
       AND (ef.language <> 'csharp' OR m.dispatch IN ('static','extension'))
       AND m.local_end_byte = 0
       AND ` + qualifiedSuffixSQL("m.qualified_name", "ed.dst_recv || '.' || ed.dst_name") + `
  JOIN files mf ON mf.id = m.file_id
 WHERE ef.worktree = ? AND mf.worktree = ?
   AND ` + sameFamilySQL + `
   -- Python: a class the call's own file declares shadows same-named ones elsewhere
   AND NOT ( ef.language = 'python' AND m.file_id <> ed.file_id
             AND EXISTS (SELECT 1 FROM nodes lc WHERE lc.file_id = ed.file_id AND lc.kind = 'class' AND lc.name = m.parent_name) )`

// Only unqualified calls can name a local function. A nested declaration
// shadows outer ones. Byte offsets also distinguish blocks on the same line.
const stratLocal = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT ed.id, target.id, 1.0, 'local'
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
       AND ed.kind = 'calls' AND ed.dst_recv = '' AND ed.syntax = ''
  CROSS JOIN nodes target ON target.id = (
       SELECT n.id FROM nodes n
        WHERE n.file_id = ed.file_id AND n.name = ed.dst_name
          AND n.local_end_byte > 0 AND n.local_start_byte <= ed.start_byte
          AND ed.start_byte < n.local_end_byte
        ORDER BY n.local_start_byte DESC, n.local_end_byte, n.start_byte, n.id LIMIT 1)
 WHERE ef.worktree = ? AND ? IS NOT NULL`

// stratSelf (S1): a bare M() or this.M() inside a class binds to a sibling method
// of the same class, linked via contains edges (class -> caller, class -> target).
// Confidence 0.95. (C#; Go self-calls use an explicit receiver and go via S2.)
// Seek by method name and parent first, then confirm the shared contains
// parent. Enumerating all siblings per call is quadratic for large classes.
// The second bound parameter is unused here but kept so every callStrategies
// entry has the same (worktree, worktree) arity; "? IS NOT NULL" is always true.
var stratSelf = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.95, 'self'
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
       AND ed.kind = 'calls' AND ed.syntax = ''
       AND (ed.dst_recv = 'this' OR (ed.dst_recv = '' AND ef.language NOT IN ` + noBareMethodSQL + `))
  CROSS JOIN nodes src ON src.id = ed.src_node_id
  CROSS JOIN nodes m ON m.name = ed.dst_name AND m.parent_name = src.parent_name
       AND m.file_id = ed.file_id AND m.kind IN ('method','property')
       AND (ed.dst_recv <> 'this' OR m.dispatch <> 'static' OR src.dispatch = 'static')
  CROSS JOIN edges pc ON pc.kind = 'contains' AND pc.dst_node_id = ed.src_node_id
  CROSS JOIN edges cm ON cm.kind = 'contains' AND cm.dst_node_id = m.id AND cm.src_node_id = pc.src_node_id
 WHERE ef.worktree = ?
   AND ? IS NOT NULL
   AND NOT EXISTS (SELECT 1 FROM edge_candidates ec WHERE ec.edge_id = ed.id)`

// stratTypedReceiver (S2): the receiver identifier resolves, via a type_binding
// in scope at the call, to type T; bind to T.<method>. Confidence 0.9.
// Join order fully pinned (see stratStatic) to avoid the planner's large-scale
// plan flip; drives files -> call edges -> scope binding -> same-name nodes.
var stratTypedReceiver = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.9, 'typed'
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
       AND ed.kind = 'calls' AND ed.dst_recv <> '' AND ed.syntax <> 'new'
  CROSS JOIN type_bindings tb ON ` + receiverInScope + `
  -- m.name = ed.dst_name drives the join via idx_nodes_name (see stratStatic).
  CROSS JOIN nodes m ON m.name = ed.dst_name
       -- Indexed pre-filter on the declaring scope; see stratStatic.
       AND m.parent_name = ` + leafSQL("tb.type_name") + `
       AND m.kind IN ('method','property','function') AND m.dispatch <> 'static' AND m.local_end_byte = 0
       AND (ed.syntax <> 'member' OR (m.kind = 'method' AND m.dispatch <> 'associated'))
       AND ` + qualifiedSuffixSQL("m.qualified_name", "tb.type_name || '.' || ed.dst_name") + `
  JOIN files mf ON mf.id = m.file_id
 WHERE ef.worktree = ? AND mf.worktree = ?
   AND ` + sameFamilySQL + `
   -- Python: a class the call's own file declares shadows same-named ones elsewhere
   AND NOT ( ef.language = 'python' AND m.file_id <> ed.file_id
             AND EXISTS (SELECT 1 FROM nodes lc WHERE lc.file_id = ed.file_id AND lc.kind = 'class' AND lc.name = m.parent_name) )`

// stratNameFallback (S5): name-only fallback — any same-name callable in the
// language family (no method for a bare Rust/Python call), capped per edge
// (locality-ordered). Confidence reflects
// AMBIGUITY: a UNIQUE same-name match is reasonably reliable (the only thing the
// call could lexically be — e.g. a Go package function) → 0.45 (medium); several
// same-name matches are genuinely ambiguous → 0.2 (low). Only fires for edges
// with no better candidate, so it never dilutes a resolved edge.
var stratNameFallback = `
INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
SELECT edge_id, dst_node_id, CASE WHEN cnt = 1 THEN 0.45 ELSE 0.2 END, 'name' FROM (
  SELECT ed.id AS edge_id, m.id AS dst_node_id,
    COUNT(*) OVER (PARTITION BY ed.id) AS cnt,
    ROW_NUMBER() OVER (PARTITION BY ed.id ORDER BY
      CASE WHEN mf.id = ed.file_id THEN 0 ELSE 1 END,
      CASE WHEN substr(mf.path,1,instr(mf.path,'/')) = substr(ef.path,1,instr(ef.path,'/'))
           THEN 0 ELSE 1 END,
      -- Stable tiebreak so the capped 10 ambiguous matches are a reproducible set
      -- (random m.id otherwise picked a different 10 each index).
      mf.path, m.start_byte, m.id) AS rn
  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id
                AND ed.kind = 'calls' AND ed.dst_name <> ''
                AND ed.dst_recv <> 'super()' -- see resolveNameFallback
                AND NOT (ef.language = 'csharp' AND ed.dst_recv = 'base')
                -- Stop after finding one candidate beyond the cap. The
                -- full Go pass uses fallbackKey.targets for the same check.
                AND NOT EXISTS (
                     SELECT 1 FROM nodes m JOIN files mf ON mf.id = m.file_id
                      WHERE mf.worktree = ef.worktree AND ` + fallbackTargetSQL + `
                      LIMIT 1 OFFSET ` + strconv.Itoa(maxFallbackTargets) + ` )
  CROSS JOIN nodes m ON m.name = ed.dst_name
  JOIN files mf ON mf.id = m.file_id
  WHERE ef.worktree = ? AND mf.worktree = ?
    AND ` + fallbackTargetSQL + `
    AND NOT EXISTS (SELECT 1 FROM edge_candidates ec WHERE ec.edge_id = ed.id)
) WHERE rn <= 10`
