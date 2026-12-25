package graph

import "strconv"

// SQL call strategies bind the worktree once as ?1. Typed, inherited
// and interface lookup share the same receiver data on both index paths.

// Pin call lookup to the worktree's files or the much smaller set of
// changed edges. Scoped strategies accumulate into _cand for comparison
// with the persisted candidates.
const allCalls = `  FROM files ef
  CROSS JOIN edges ed ON ed.file_id = ef.id`
const changedCalls = `  FROM _resolve_scope rs
  CROSS JOIN edges ed ON ed.id = rs.edge_id
  CROSS JOIN files ef ON ef.id = ed.file_id`

var (
	stratTypedReceiver = typedReceivers("edge_candidates")
	stratGoPromoted    = goPromoted("edge_candidates")
	stratInterface     = interfaceReceivers("edge_candidates")
	stratInherited     = inheritedReceivers("edge_candidates", allCalls)
)

// Match the exclusions marked by bindPythonTypes and markModuleBindings
// during whole-index resolution. The scoped receiver table is indexed by edge.
const pythonTypeCall = `EXISTS (SELECT 1 FROM recv_types rt WHERE rt.edge_id=ed.id AND rt.python_class IS NOT NULL)`

// An inherited method can remain useful as a low-confidence lead when
// the class derives from a re-export or an external dependency.
const noPythonParent = `NOT EXISTS (SELECT 1 FROM edges ext WHERE ext.kind='extends' AND ext.src_node_id=rt.python_class)`
const pythonTypeFallback = `(ef.language<>'python' OR NOT (
    EXISTS (SELECT 1 FROM recv_types rt WHERE rt.edge_id=ed.id AND rt.python_class IS NOT NULL AND ` + noPythonParent + `)
    OR (ed.dst_recv='' AND EXISTS (SELECT 1 FROM module_calls mc WHERE mc.edge_id=ed.id AND mc.name<>ed.dst_name))))`

// stratImplicitCtor (S6) links a remaining construction to its type, e.g.
// a positional record with an implicit constructor. Explicit constructor
// definitions and callable matches have already taken precedence.
var stratImplicitCtor = `
INSERT OR IGNORE INTO _cand(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.45, 'ctor'
` + changedCalls + `
       AND ed.kind = 'calls' AND ed.dst_name <> ''
  CROSS JOIN nodes m ON m.kind IN ('class','record','struct') AND m.name = ed.dst_name
  JOIN files mf ON mf.id = m.file_id
 WHERE ef.worktree = ?1 AND mf.worktree = ?1
   AND ` + sameFamilySQL + `
   AND ` + ctorCallSite + `
   AND ` + pythonTypeFallback + `
   AND m.dispatch <> 'explicit_ctor' AND ` + acceptsSQL("ed.arg_count", "m") + `
   AND (ef.language NOT IN ('csharp','java','ruby') OR ` + qualifiedTypeSQL("m.qualified_name", "ed", "ed.dst_name") + `)
   AND NOT EXISTS (SELECT 1 FROM _cand ec0 WHERE ec0.edge_id = ed.id)`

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
  CROSS JOIN nodes m INDEXED BY idx_nodes_name_parent ON m.name = ` + method + `
       AND m.parent_name = ` + leafSQL("impl.name") + `
       AND m.kind = 'method' AND m.dispatch <> 'static'
       AND (m.dispatch NOT GLOB 'explicit:*' OR
            (iface.kind='interface' AND
             (m.dispatch='explicit:global::' || iface.qualified_name OR
              ` + qualifiedNameSQL("iface.qualified_name", "substr(m.dispatch,length('explicit:')+1)", "0") + `)))
  CROSS JOIN edges cm ON cm.kind = 'contains' AND cm.dst_node_id = m.id
       AND ` + sameOwnerSQL("impl.id", "cm.src_node_id")
}

// Defaults and params expansion are decided at the receiver's declared
// type. The implementation can omit either modifier. When typed resolution
// already selected a contract, compare the number of formal parameters.
func implementationArgs(candidates, edge, count string) string {
	typed := "ec.edge_id=" + edge + " AND ec.method='typed'"
	return `(` + count + ` < 0 OR m.param_count < 0 OR
	    CASE WHEN EXISTS (SELECT 1 FROM ` + candidates + ` ec WHERE ` + typed + `)
	         THEN EXISTS (SELECT 1 FROM ` + candidates + ` ec
	          JOIN nodes contract ON contract.id=ec.dst_node_id
	          WHERE ` + typed + ` AND (contract.param_count<0 OR contract.param_count=m.param_count))
	         ELSE ` + acceptsSQL(count, "m") + ` END)`
}

// Go receivers named without a qualifier must share both package
// and directory with the declaration. An imported package's spelling
// alone is weaker evidence, since aliases and module roots can differ.
const goMethodVisible = `mf.go_package<>'' AND EXISTS (
    SELECT 1 FROM files src WHERE src.id=rt.file_id
       AND (mf.path NOT GLOB '*_test.go' OR src.path GLOB '*_test.go')
       AND CASE WHEN instr(rt.type_name,'.')=0 THEN src.go_package=mf.go_package
            ELSE src.go_package<>mf.go_package
              AND substr(mf.go_package,-instr(rt.type_name,'.')-1)='/'||substr(rt.type_name,1,instr(rt.type_name,'.')) END)`

// For self.method() and Self::method() in a Rust inherent impl, use
// containment to distinguish the caller's own definition from a namesake
// in another module or crate. Leave split impls and conditional duplicates
// alone if this block has no unique matching method.
var rustSelfMethods = `
UPDATE recv_types AS rt SET rust_method=(
    SELECT min(m.id)
      FROM edges ed
      CROSS JOIN edges pc ON pc.dst_node_id=ed.src_node_id AND pc.kind='contains'
      CROSS JOIN nodes owner ON owner.id=pc.src_node_id AND owner.kind='impl'
           AND owner.dispatch='inherent' AND owner.name=rt.type_name
      CROSS JOIN nodes m ON m.name=rt.dst_name AND m.parent_name=owner.name
           AND m.file_id=owner.file_id AND m.kind='method'
           AND (rt.syntax<>'member' OR m.dispatch<>'associated')
           AND ` + acceptsSQL("rt.arg_count", "m") + `
      CROSS JOIN edges cm ON cm.dst_node_id=m.id AND cm.kind='contains' AND cm.src_node_id=owner.id
     WHERE ed.id=rt.edge_id AND ed.dst_recv IN ('self','Self')
    HAVING count(*)=1
) WHERE rt.ef_language='rust'`

// Match the call targets retained by resolveMaps.indexNode. A PHP
// property is never a method. In Kotlin a property can hold a function,
// but the spelling alone does not establish that it is callable.
const callableMemberSQL = `(mf.language<>'php' OR m.kind='method')
   AND (mf.language<>'kotlin' OR m.kind<>'property')`

// S2 resolves the nearest in-scope type for each receiver. Python
// classes in the caller's file take precedence over namesakes elsewhere.
func typedReceivers(candidates string) string {
	return `
INSERT OR IGNORE INTO ` + candidates + `(edge_id, dst_node_id, confidence, method)
SELECT rt.edge_id, m.id, CASE WHEN rt.ef_language='go' AND instr(rt.type_name,'.')>0 THEN 0.6 ELSE 0.9 END, 'typed'
  FROM recv_types rt
  CROSS JOIN nodes m ON m.name = rt.dst_name
       AND m.parent_name = ` + leafSQL("rt.type_name") + `
       AND m.kind IN ('method','property','function') AND m.dispatch NOT IN ('static','anonymous') AND m.local_end_byte = 0
       AND m.dispatch NOT GLOB 'explicit:*'
       AND ` + acceptsSQL("rt.arg_count", "m") + `
       AND (rt.syntax <> 'member' OR (m.kind = 'method' AND m.dispatch <> 'associated'))
       AND (rt.ef_language='go' OR ` + qualifiedNameSQL("m.qualified_name", "rt.type_name || '.' || rt.dst_name", "rt.rooted") + `)
  JOIN files mf ON mf.id = m.file_id
 WHERE mf.worktree = ?1
   AND ` + callableMemberSQL + `
   AND ` + familySQL("rt.ef_language", "mf.language") + `
   AND (rt.ef_language<>'go' OR (rt.type_name<>'' AND m.kind='method' AND ` + goMethodVisible + `))
   -- A shared borrow can still select a trait method when the inherent
   -- method needs a mutable borrow. Preserve those possible targets.
   AND (rt.rust_method IS NULL OR m.id=rt.rust_method OR (rt.syntax='member' AND EXISTS (
         SELECT 1 FROM edges cm CROSS JOIN nodes owner ON owner.id=cm.src_node_id
         CROSS JOIN edges trait ON trait.src_node_id=owner.id AND trait.kind='extends'
          WHERE cm.dst_node_id=m.id AND cm.kind='contains'
            AND owner.kind='impl')))
   AND (rt.python_class IS NULL OR EXISTS (
        SELECT 1 FROM edges cm WHERE cm.kind='contains' AND cm.dst_node_id=m.id AND cm.src_node_id=rt.python_class))
   -- Python: a class the call's own file declares shadows same-named ones elsewhere
   AND NOT ( rt.local_class AND m.file_id <> rt.file_id )`
}

// Only an unambiguous method promoted from one local embedded type can
// supply a target. A directly declared method or field takes precedence.
// See parse.goEmbedding for the comma-delimited dispatch format.
func goPromoted(candidates string) string {
	return `
INSERT OR IGNORE INTO ` + candidates + `(edge_id,dst_node_id,confidence,method)
SELECT rt.edge_id,min(m.id),0.9,'typed'
  FROM recv_types rt
  CROSS JOIN files src ON src.id=rt.file_id AND src.worktree=?1
  CROSS JOIN nodes owner ON owner.name=rt.type_name AND owner.kind='type'
       AND owner.dispatch GLOB 'embed,*' AND instr(owner.dispatch,','||rt.dst_name||',')=0
  CROSS JOIN files def ON def.id=owner.file_id AND def.go_package=src.go_package AND def.worktree=?1
  CROSS JOIN nodes m ON m.name=rt.dst_name AND m.kind='method'
       AND m.parent_name=substr(owner.dispatch,7,instr(substr(owner.dispatch,7),',')-1)
  CROSS JOIN files mf ON mf.id=m.file_id AND mf.go_package=src.go_package AND mf.worktree=?1
 WHERE rt.ef_language='go' AND src.go_package<>''
   AND (src.path GLOB '*_test.go' OR (def.path NOT GLOB '*_test.go' AND mf.path NOT GLOB '*_test.go'))
   AND NOT EXISTS (SELECT 1 FROM ` + candidates + ` prior WHERE prior.edge_id=rt.edge_id)
 GROUP BY rt.edge_id HAVING count(*)=1`
}

// stratInterface (S4, C#/Rust/Python): the receiver's bound type T is an interface, base
// class or trait; expand to <method> on each implementing/deriving type (a Rust
// impl block), found via the extends edges (X extends/implements T) and X's
// contained methods, in the call's language family (a C# T is never a Python
// call's). Confidence 0.5 — a set of possible dispatch targets. Go interfaces are structural (no
// extends edge), so this yields nothing for Go (intended: Go stays S5).
//
// A popular contract can have thousands of callers. Expand each receiver type
// and method just once, then apply locality, language and arity per call.
func interfaceReceivers(candidates string) string {
	return `
INSERT OR IGNORE INTO ` + candidates + `(edge_id, dst_node_id, confidence, method)
WITH implementations AS MATERIALIZED (
  SELECT rt.type_name, rt.rooted, rt.dst_name, iface.file_id AS contract, iface.id AS contract_id,
         m.id, m.dispatch, m.min_args, m.param_count, m.variadic, mf.language
    FROM (SELECT DISTINCT type_name, rooted, dst_name FROM recv_types) rt
    CROSS JOIN nodes iface ON iface.name = ` + leafSQL("rt.type_name") + `
       AND iface.kind IN ('interface','class','trait')
       AND ` + qualifiedNameSQL("iface.qualified_name", "rt.type_name", "rt.rooted") + `
    CROSS JOIN edges ext ON ext.kind IN ` + typeEdgeKinds + ` AND ext.dst_node_id = iface.id
    ` + implementationMethods("rt.dst_name") + `
    JOIN files mf ON mf.id = m.file_id AND mf.worktree = ?1
)
SELECT rt.edge_id, m.id, 0.5, 'iface'
  FROM recv_types rt
  JOIN implementations m USING (type_name, rooted, dst_name)
 WHERE rt.rust_method IS NULL
   AND ` + implementationArgs(candidates, "rt.edge_id", "rt.arg_count") + `
   AND (rt.syntax <> 'member' OR m.dispatch <> 'associated')
   AND ` + familySQL("rt.ef_language", "m.language") + `
   AND (rt.python_class IS NULL OR m.contract_id=rt.python_class)
   AND NOT (rt.local_class AND m.contract <> rt.file_id)`
}

// A Java or C# call on this, including an implicit this, can use a base method
// after local and sibling lookup have failed. An explicit parent call starts
// in the parent, including inside an override with the same name.
func inheritedSelfCall(candidates string) string {
	return `((ef.language='csharp' AND ed.dst_recv='base') OR
    (ef.language='java' AND ed.dst_recv='super') OR
    (ed.dst_recv IN ('','this') AND NOT EXISTS (
      SELECT 1 FROM ` + candidates + ` ec WHERE ec.edge_id = ed.id)))`
}

// S2b resolves inherited methods on Python, PHP, Java and C# receivers. A bound type
// without a direct match can use the nearest declaration in its ancestry.
// Explicit super().m(), super.m() and base.M() start above the enclosing
// class. Python also permits lookup on a class named by the receiver.
func inheritedReceivers(candidates, source string) string {
	return `
INSERT OR IGNORE INTO ` + candidates + `(edge_id, dst_node_id, confidence, method)
WITH RECURSIVE calls AS MATERIALIZED (
  SELECT ed.id AS edge_id, ed.dst_name, ed.dst_recv, ed.file_id, ed.start_byte, ed.rooted, ed.arg_count, ef.language, ed.src_node_id
` + source + `
   WHERE ef.worktree = ?1 AND ed.kind = 'calls' AND ed.syntax <> 'new'
     AND ((ef.language = 'python' AND (ed.dst_recv GLOB '[A-Z]*' OR ed.dst_recv = 'super()'))
       OR (ef.language IN ('csharp','java') AND ` + inheritedSelfCall(candidates) + `))
), recv AS MATERIALIZED (
  SELECT edge_id, dst_name, file_id, type_name, rooted, arg_count, python_class FROM recv_types rt
   WHERE ef_language = 'python'
      OR (ef_language IN ('csharp','java','php') AND NOT EXISTS (SELECT 1 FROM ` + candidates + ` ec WHERE ec.edge_id = rt.edge_id))
  UNION
  SELECT edge_id, dst_name, file_id, dst_recv, rooted, arg_count, NULL FROM calls
   WHERE language = 'python' AND dst_recv GLOB '[A-Z]*'
     AND edge_id NOT IN (SELECT edge_id FROM recv_types WHERE python_class IS NOT NULL)` + stratInheritedTail
}

// stratInheritedTail is S2b after calls (with each caller's span) and
// recv(edge_id, dst_name, file_id, type_name, rooted, arg_count, python_class): the classes each type names (the
// call file's own, else all), the class each super() call is written in, their
// ancestors, and per class and method name the nearest declaration at or above
// the floor (0, or 1 for super(), which skips the class itself). Each step runs
// once per distinct class or name, not per call: a test class's thousand
// self.assert*() calls climb its hierarchy once.
var stratInheritedTail = `
), owners AS MATERIALIZED (
  -- A generated file can have tens of thousands of declarations and
  -- calls. Collect just its enclosing types once, then join by file.
  SELECT n.file_id, n.id, n.start_byte, n.end_byte
    FROM (SELECT DISTINCT file_id FROM calls) cf
    CROSS JOIN nodes n ON n.file_id = cf.file_id AND n.kind IN ('class','record')
), supers AS MATERIALIZED (
  SELECT edge_id, dst_name, arg_count, root_id FROM (
    SELECT c.edge_id, c.dst_name, c.arg_count, k.id AS root_id,
           ROW_NUMBER() OVER (PARTITION BY c.edge_id ORDER BY k.end_byte - k.start_byte) AS innermost
      FROM calls c
      CROSS JOIN owners k ON k.file_id = c.file_id
           AND k.start_byte <= c.start_byte AND c.start_byte < k.end_byte
     WHERE (c.language = 'python' AND c.dst_recv = 'super()')
        OR (c.language = 'csharp' AND c.dst_recv IN ('base','','this'))
        -- A method declared in an anonymous class inside a method does
        -- not inherit the enclosing named class's base.
        OR (c.language = 'java' AND c.dst_recv IN ('super','','this')
            AND (c.src_node_id=k.id OR EXISTS (
                SELECT 1 FROM edges cm WHERE cm.kind='contains'
                 AND cm.dst_node_id=c.src_node_id AND cm.src_node_id=k.id))))
   WHERE innermost = 1
), pairs AS MATERIALIZED (
  SELECT DISTINCT type_name, file_id, rooted, python_class,
         substr(type_name, length(rtrim(type_name, replace(type_name,'.',''))) + 1) AS leaf
    FROM recv
), local AS MATERIALIZED (
  SELECT p.type_name, p.file_id, p.rooted, t.id AS root_id
    FROM pairs p
    -- Likewise avoid enumerating every declaration for each type name.
    CROSS JOIN nodes t INDEXED BY idx_nodes_name ON t.name = p.type_name
         AND t.kind IN ('class','record','interface') AND t.file_id = p.file_id
         AND (p.rooted=0 OR t.qualified_name=p.type_name)
   WHERE p.python_class IS NULL
), roots AS MATERIALIZED (
  SELECT type_name, file_id, rooted, python_class AS root_id, python_class FROM pairs WHERE python_class IS NOT NULL
  UNION ALL
  SELECT type_name, file_id, rooted, root_id, NULL FROM local
  UNION ALL
  SELECT p.type_name, p.file_id, p.rooted, t.id, NULL
    FROM pairs p
    JOIN files pf ON pf.id = p.file_id
    CROSS JOIN nodes t ON t.name = p.leaf AND t.kind IN ('class','record','interface')
         AND ((p.rooted=0 AND p.leaf = p.type_name) OR t.qualified_name = p.type_name
              OR (pf.language='java' AND p.rooted=0 AND
                  substr('.'||t.qualified_name, -length('.'||p.type_name))='.'||p.type_name))
    JOIN files tf ON tf.id = t.file_id AND tf.language = pf.language AND tf.worktree = pf.worktree
   WHERE p.python_class IS NULL AND NOT EXISTS (SELECT 1 FROM local l WHERE l.type_name = p.type_name AND l.file_id = p.file_id AND l.rooted=p.rooted)
), anc(root_id, node_id, depth) AS (
  SELECT root_id, root_id, 0 FROM (SELECT root_id FROM roots UNION SELECT root_id FROM supers)
  UNION
  SELECT anc.root_id, ext.dst_node_id, anc.depth + 1
    FROM anc
    CROSS JOIN edges ext ON ext.src_node_id = anc.node_id AND ext.kind = 'extends'
   WHERE ext.dst_node_id IS NOT NULL AND anc.depth < 8
  UNION
  SELECT anc.root_id, ext.dst_node_id, anc.depth + 1
    FROM anc CROSS JOIN nodes part ON part.id=anc.node_id
    ` + partialPeers + `
    CROSS JOIN edges ext ON ext.src_node_id=peer.id AND ext.kind='extends'
   WHERE ext.dst_node_id IS NOT NULL AND anc.depth < 8
), asks AS MATERIALIZED (
  SELECT DISTINCT ro.root_id, r.dst_name, r.arg_count, 0 AS floor
    FROM recv r
    CROSS JOIN roots ro ON ro.type_name = r.type_name AND ro.file_id = r.file_id AND ro.rooted=r.rooted AND ro.python_class IS r.python_class
  UNION
  SELECT DISTINCT root_id, dst_name, arg_count, 1 FROM supers
), found AS MATERIALIZED (
  SELECT a.root_id, a.dst_name, a.arg_count, a.floor, m.id AS dst_node_id,
         COALESCE(py.position, anc.depth) AS depth,
         MIN(COALESCE(py.position, anc.depth)) OVER (PARTITION BY a.root_id, a.dst_name, a.arg_count, a.floor) AS nearest
    FROM asks a
    CROSS JOIN anc ON anc.root_id = a.root_id AND anc.depth >= a.floor
    CROSS JOIN nodes cls ON cls.id = anc.node_id
    CROSS JOIN nodes m ON m.name = a.dst_name AND m.parent_name = cls.name AND m.kind = 'method'
         AND m.dispatch <> 'static' AND m.dispatch NOT GLOB 'explicit:*'
       AND ` + acceptsSQL("a.arg_count", "m") + `
    CROSS JOIN edges cm ON cm.dst_node_id = m.id AND cm.kind = 'contains' AND ` + sameOwnerSQL("anc.node_id", "cm.src_node_id") + `
    JOIN files mf ON mf.id = m.file_id
    LEFT JOIN python_mro py ON py.root_id=a.root_id AND py.node_id=anc.node_id
   WHERE mf.worktree = ?1
     -- C# base calls and class receivers cannot dispatch directly to
     -- interface declarations. An interface can inherit another interface.
     AND (cls.kind <> 'interface' OR EXISTS (
          SELECT 1 FROM nodes root WHERE root.id = a.root_id AND root.kind = 'interface'))
)
SELECT r.edge_id, f.dst_node_id, 0.9, 'typed'
  FROM recv r
  CROSS JOIN roots ro ON ro.type_name = r.type_name AND ro.file_id = r.file_id AND ro.rooted=r.rooted AND ro.python_class IS r.python_class
  CROSS JOIN found f ON f.root_id = ro.root_id AND f.dst_name = r.dst_name AND f.arg_count=r.arg_count AND f.floor = 0
 WHERE f.depth = f.nearest AND f.depth > 0
UNION ALL
SELECT s.edge_id, f.dst_node_id, 0.9, 'typed'
  FROM supers s
  CROSS JOIN found f ON f.root_id = s.root_id AND f.dst_name = s.dst_name AND f.arg_count=s.arg_count AND f.floor = 1
 WHERE f.depth = f.nearest`

// stratStatic (S3): the receiver token is itself a type name T (Foo.Create());
// bind to T.<method>. Confidence 0.9. A receiver that is a variable (no matching
// type-qualified node) simply yields no rows here.
// Drive from the changed edges before seeking same-name methods. Reversing
// this join can require a transient index over the whole graph.
var stratStatic = `
INSERT OR IGNORE INTO _cand(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.9, 'static'
` + changedCalls + `
       AND ed.kind = 'calls' AND ed.dst_recv <> '' AND ed.syntax NOT IN ('new','member')
       AND ef.language<>'go'
       AND (ef.language NOT IN ('java','php') OR NOT EXISTS (
            SELECT 1 FROM recv_types rt WHERE rt.edge_id=ed.id AND rt.type_name<>'dynamic'))
       AND (ef.language<>'python' OR (NOT ` + pythonTypeCall + ` AND NOT EXISTS (
            SELECT 1 FROM module_calls mc WHERE mc.edge_id=ed.id AND ` + moduleReceiverSQL + `)))
  -- Seek on idx_nodes_name_parent, then check the full receiver suffix.
  CROSS JOIN nodes m ON m.name = ed.dst_name
       AND m.parent_name = ` + leafSQL("ed.dst_recv") + `
       AND (m.kind IN ('method','property','function') OR (ef.language = 'dart' AND m.kind = 'constructor'))
       AND (ef.language <> 'csharp' OR m.dispatch IN ('static','extension'))
       AND (ef.language <> 'kotlin' OR m.kind='function' OR NOT EXISTS (
            SELECT 1 FROM recv_types rt WHERE rt.edge_id=ed.id AND rt.type_name<>'dynamic'))
       AND (m.dispatch <> 'anonymous' OR instr(ed.dst_recv,'.') > 0)
       AND ` + acceptsSQL("ed.arg_count", "m") + `
       AND m.local_end_byte = 0
       AND ` + qualifiedNameSQL("m.qualified_name", "ed.dst_recv || '.' || ed.dst_name", "ed.rooted") + `
  JOIN files mf ON mf.id = m.file_id
 WHERE ef.worktree = ?1 AND mf.worktree = ?1
   AND ` + callableMemberSQL + `
   AND ` + sameFamilySQL + `
   -- Python: a class the call's own file declares shadows same-named ones elsewhere
   AND NOT ( ef.language = 'python' AND m.file_id <> ed.file_id
             AND EXISTS (SELECT 1 FROM nodes lc WHERE lc.file_id = ed.file_id AND lc.kind = 'class' AND lc.name = m.parent_name) )`

// Only unqualified calls can name a local function. A nested declaration
// shadows outer ones. Byte offsets also distinguish blocks on the same line.
var stratLocal = `
INSERT OR IGNORE INTO _cand(edge_id, dst_node_id, confidence, method)
SELECT ed.id, target.id, 1.0, 'local'
` + changedCalls + `
       AND ed.kind = 'calls' AND ed.dst_recv = '' AND ed.syntax = ''
  CROSS JOIN nodes target ON target.id = (
       SELECT n.id FROM nodes n
        WHERE n.file_id = ed.file_id AND n.name = ed.dst_name
          AND n.local_end_byte > 0 AND n.local_start_byte <= ed.start_byte
          AND ed.start_byte < n.local_end_byte AND ` + acceptsSQL("ed.arg_count", "n") + `
        ORDER BY n.local_start_byte DESC, n.local_end_byte, n.start_byte, n.id LIMIT 1)
 WHERE ef.worktree = ?1`

// A partial declaration and its peers stay in one worktree. Only C#
// owners carry the partial marker, which includes nested generic arities.
const partialPeers = `
  CROSS JOIN nodes peer ON peer.qualified_name=part.qualified_name
        AND part.dispatch GLOB 'partial:*' AND peer.dispatch=part.dispatch
        AND peer.id<>part.id
  JOIN files pf ON pf.id=part.file_id
  JOIN files other ON other.id=peer.file_id AND other.worktree=pf.worktree`

func sameOwnerSQL(left, right string) string {
	return `(` + left + ` = ` + right + ` OR EXISTS (
        SELECT 1 FROM nodes part ` + partialPeers + `
         WHERE part.id=` + left + ` AND peer.id=` + right + `))`
}

// stratSelf (S1): a bare M() or this.M() inside a class binds to a sibling method
// of the same class, linked via contains edges (class -> caller, class -> target).
// Confidence 0.95. (C#; Go self-calls use an explicit receiver and go via S2.)
// Seek by method name and parent first, then confirm the shared contains
// parent. Enumerating all siblings per call is quadratic for large classes.
var stratSelf = `
INSERT OR IGNORE INTO _cand(edge_id, dst_node_id, confidence, method)
SELECT ed.id, m.id, 0.95, 'self'
` + changedCalls + `
       AND ed.kind = 'calls' AND ed.syntax = ''
       AND (ed.dst_recv = 'this' OR (ed.dst_recv = '' AND ef.language NOT IN ` + noBareMethodSQL + `))
  CROSS JOIN nodes src ON src.id = ed.src_node_id
  CROSS JOIN nodes m ON m.name = ed.dst_name AND m.parent_name = src.parent_name
       AND m.kind IN ('method','property') AND m.dispatch NOT GLOB 'explicit:*'
       AND ` + acceptsSQL("ed.arg_count", "m") + `
       AND (ed.dst_recv <> 'this' OR m.dispatch <> 'static' OR src.dispatch = 'static')
  CROSS JOIN edges pc ON pc.kind = 'contains' AND pc.dst_node_id = ed.src_node_id
  CROSS JOIN edges cm ON cm.kind = 'contains' AND cm.dst_node_id = m.id
       AND ` + sameOwnerSQL("pc.src_node_id", "cm.src_node_id") + `
  JOIN files mf ON mf.id = m.file_id
 WHERE ef.worktree = ?1 AND mf.worktree = ?1
   AND ` + callableMemberSQL + `
   AND NOT EXISTS (SELECT 1 FROM _cand ec WHERE ec.edge_id = ed.id)`

// stratNameFallback (S5): name-only fallback — any same-name callable in the
// language family (no method for a bare Rust/Python call), capped per edge
// (locality-ordered). Confidence reflects
// AMBIGUITY: a UNIQUE same-name match is reasonably reliable (the only thing the
// call could lexically be — e.g. a Go package function) → 0.45 (medium); several
// same-name matches are genuinely ambiguous → 0.2 (low). Only fires for edges
// with no better candidate, so it never dilutes a resolved edge.
var stratNameFallback = `
INSERT OR IGNORE INTO _cand(edge_id, dst_node_id, confidence, method)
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
` + changedCalls + `
                AND ed.kind = 'calls' AND ed.dst_name <> ''
                AND ed.dst_recv <> 'super()' -- see resolveNameFallback
                AND ` + pythonTypeFallback + `
                AND NOT (ef.language = 'csharp' AND ed.dst_recv = 'base')
                AND NOT (ef.language = 'java' AND ed.dst_recv = 'super')
                AND (ed.dst_recv <> '' OR ef.language NOT IN ('javascript','typescript','tsx')
                     OR NOT EXISTS (SELECT 1 FROM module_calls mc` + throughReexport + ` WHERE mc.edge_id=ed.id))
                -- Stop after finding one candidate beyond the cap. The
                -- full Go pass uses fallbackKey.targets for the same check.
                AND NOT EXISTS (
                     SELECT 1 FROM nodes m JOIN files mf ON mf.id = m.file_id
                      WHERE mf.worktree = ef.worktree AND ` + fallbackTargetSQL + `
                      LIMIT 1 OFFSET ` + strconv.Itoa(maxFallbackTargets) + ` )
  CROSS JOIN nodes m ON m.name = ed.dst_name
  JOIN files mf ON mf.id = m.file_id
  WHERE ef.worktree = ?1 AND mf.worktree = ?1
    AND ` + fallbackTargetSQL + `
    AND NOT EXISTS (SELECT 1 FROM _cand ec WHERE ec.edge_id = ed.id)
) WHERE rn <= 10`
