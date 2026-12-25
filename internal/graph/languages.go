package graph

import (
	"slices"
	"sort"
	"strings"
)

// Languages that routinely share code in a single build. All other
// languages form their own family. Full and incremental resolution both
// use these groups (including the cap on ambiguous name-only matches).
var webLanguages = []string{"typescript", "tsx", "javascript", "vue", "svelte"}

var languageFamilies = [][]string{
	webLanguages,
	{"c", "cpp", "objc"},
	{"java", "kotlin", "scala"},
}

func sameLangFamily(a, b string) bool {
	if a == b {
		return true
	}
	for _, group := range languageFamilies {
		if slices.Contains(group, a) {
			return slices.Contains(group, b)
		}
	}
	return false
}

func isWebLang(id string) bool { return slices.Contains(webLanguages, id) }

// familySQL is evaluated at package initialization with internal column
// names and static language IDs. No repository or user data is interpolated.
func familySQL(a, b string) string {
	terms := []string{a + " = " + b}
	for _, group := range languageFamilies {
		list := " IN ('" + strings.Join(group, "','") + "')"
		terms = append(terms, "("+a+list+" AND "+b+list+")")
	}
	return "(" + strings.Join(terms, " OR ") + ")"
}

var sameFamilySQL = familySQL("ef.language", "mf.language")

// A bare function call cannot dispatch to an instance method in these languages.
var noBareMethods = append([]string{"go", "rust", "python", "php", "c", "objc"}, webLanguages...)
var noBareMethodSQL = languageListSQL(noBareMethods)

func languageListSQL(langs []string) string {
	return "('" + strings.Join(langs, "','") + "')"
}

const maxFallbackTargets = 50

type fallbackKey struct {
	caller     *resolveNode // only needed for names with private candidates
	localFile  string       // unqualified construction with a visible type in this file
	argCount   int
	lang, name string
	qualifier  string
	rooted     bool
	syntax     string
	bare       bool
	bound      bool
}

// targets is the full-index equivalent of fallbackTargetSQL. A constructor
// has different possible callees than an ordinary call with the same spelling.
// Bare calls and qualified calls can also have distinct target sets.
func (k fallbackKey) targets(index *resolveMaps) []denormWinner {
	var eligible []denormWinner
	for _, m := range index.callable[k.name] {
		if !sameLangFamily(k.lang, index.files[m.fileID].lang) || !k.matches(m) || m.private && !index.insideType(k.caller, m.parentID) {
			continue
		}
		if len(eligible) == maxFallbackTargets {
			return nil
		}
		eligible = append(eligible, denormWinner{
			dstID: m.id, path: index.files[m.fileID].path, start: m.start, conf: .2,
		})
	}
	if len(eligible) == 1 {
		eligible[0].conf = .45
	}
	// All callers share the same order within each locality tier.
	// Only the tiers depend on the caller's file.
	if len(eligible) > 1 {
		sort.Slice(eligible, func(i, j int) bool { return betterCandidate(eligible[i], eligible[j]) })
	}
	return eligible
}

func (k fallbackKey) matches(m *resolveNode) bool {
	args := k.argCount
	if args >= 0 && !k.bare && m.dispatch == "extension" {
		// In x.Foo(arg), x supplies the first parameter. A direct static
		// call Extensions.Foo(x, arg) was already checked by resolveStatic.
		args++
	}
	if !m.accepts(args) {
		return false
	}
	if k.syntax == "new" {
		if k.localFile != "" && m.fileID != k.localFile {
			return false
		}
		if (k.rooted || k.qualifier != "") && !matchesQualified(m.qn, k.qualifier, k.name+"."+k.name, k.rooted) {
			return false
		}
		return m.kind == "constructor" && m.dispatch != "static" || m.kind == "function" && isWebLang(k.lang)
	}
	if m.kind == "constructor" || strings.HasPrefix(m.dispatch, "explicit:") || !k.bare && m.dispatch == "static" {
		return false
	}
	// A Rust dot call requires a receiver. A path can still name a free
	// function in a module, but only type-aware lookup can identify an
	// associated function or a method called through a type.
	switch k.syntax {
	case "type_hint":
		return k.lang == "csharp" && m.dispatch == "extension"
	case "member":
		return m.kind == "method" && m.dispatch != "associated"
	case "path":
		return m.kind == "function"
	}
	// If we know the receiver, normal member and base lookup have already
	// run. An unrelated class's Add cannot implement List<T>.Add. An
	// extension method remains possible without knowing all imports.
	if k.bound && (k.lang == "go" || k.lang == "java" || k.lang == "php" || k.lang == "csharp" && m.dispatch != "extension") {
		return false
	}
	return m.kind != "method" || !k.bare || !slices.Contains(noBareMethods, k.lang)
}

type callParameters struct {
	minArgs, paramCount int
	variadic            bool
}

// A negative count denotes incomplete or unavailable syntax. In that case
// leave the candidate for the other resolution rules to consider.
func (p callParameters) accepts(n int) bool {
	return n < 0 || p.paramCount < 0 || n >= p.minArgs && (p.variadic || n <= p.paramCount)
}

// Keep the in-memory and SQL paths equivalent. Both inputs are internal
// column names or expressions, never user-provided strings.
func acceptsSQL(count, target string) string {
	return `(` + count + ` < 0 OR ` + target + `.param_count < 0 OR
	    (` + count + ` >= ` + target + `.min_args AND
	        (` + target + `.variadic OR ` + count + ` <= ` + target + `.param_count)))`
}

// A rooted reference can only denote a declaration at the exact path.
// Ordinary paths may be relative to a namespace or imported type.
func matchesQualified(name, qualifier, leaf string, rooted bool) bool {
	if qualifier != "" {
		leaf = qualifier + "." + leaf
	}
	return name == leaf || !rooted && strings.HasSuffix(name, "."+leaf)
}

// The incremental counterpart of buildReceiverTypes. All strategies match
// the call site itself, including top-level calls without an enclosing node.
func receiverInScope(name string) string {
	return `ed.rooted=0 AND tb.file_id = ed.file_id AND tb.name = ` + name + `
       AND tb.scope_start_byte <= ed.start_byte AND ed.start_byte < tb.scope_end_byte
       AND NOT EXISTS (
         SELECT 1 FROM type_bindings inner_tb
          WHERE inner_tb.file_id = tb.file_id AND inner_tb.name = tb.name
            AND inner_tb.scope_start_byte <= ed.start_byte AND ed.start_byte < inner_tb.scope_end_byte
            AND (inner_tb.scope_start_byte > tb.scope_start_byte OR
                 (inner_tb.scope_start_byte = tb.scope_start_byte AND inner_tb.scope_end_byte < tb.scope_end_byte)))`
}

// A primary or default constructor visible in the caller's own scope
// should not lose to an explicit constructor from another file just because
// explicit constructors are tried first. Ignore unrelated sibling namespaces.
func (m *resolveMaps) localConstruction(e *callSite) bool {
	if e.dstRecv != "" || e.rooted || e.source == nil {
		return false
	}
	for _, t := range m.types[e.dstName] {
		if t.fileID == e.fileID && t.paramCount >= 0 && t.accepts(e.argCount) {
			scope := strings.TrimSuffix(t.qn, e.dstName)
			if strings.HasPrefix(e.source.qn+".", scope) {
				return true
			}
		}
	}
	return false
}

var localConstructionSQL = `EXISTS (
    SELECT 1 FROM nodes src
    CROSS JOIN nodes t ON t.file_id=ed.file_id AND t.name=ed.dst_name
       AND t.kind IN ('class','record','struct') AND t.param_count>=0
       AND ` + acceptsSQL("ed.arg_count", "t") + `
       AND substr(src.qualified_name||'.',1,length(t.qualified_name)-length(t.name))
             = substr(t.qualified_name,1,length(t.qualified_name)-length(t.name))
    WHERE src.id=ed.src_node_id)`

// Use exactly the same predicate to count eligible targets and to rank them.
const fallbackArgCount = `(ed.arg_count + (ed.arg_count>=0 AND ed.dst_recv<>'' AND m.dispatch='extension'))`

// Private members cannot explain an unknown receiver outside their
// declaring type. The declaration's span includes nested types. Partial
// declarations in other files have the same access.
const privateInScope = `EXISTS (
    SELECT 1 FROM edges owner
    CROSS JOIN nodes part ON part.id=owner.src_node_id
    WHERE owner.kind='contains' AND owner.dst_node_id=m.id
      AND ((part.file_id=ed.file_id AND ed.start_byte>=part.start_byte AND ed.start_byte<part.end_byte)
        OR (part.dispatch GLOB 'partial:*' AND EXISTS (
             SELECT 1 FROM nodes decl
             WHERE decl.file_id=ed.file_id AND decl.qualified_name=part.qualified_name
               AND decl.dispatch=part.dispatch
               AND ed.start_byte>=decl.start_byte AND ed.start_byte<decl.end_byte))))`

var fallbackTargetSQL = `m.name = ed.dst_name AND m.local_end_byte = 0 AND ` + sameFamilySQL + `
    AND ` + acceptsSQL(fallbackArgCount, "m") + `
    AND (m.is_private=0 OR ` + privateInScope + `)
    AND ( (ed.syntax = 'new' AND (ef.language NOT IN ('csharp','java')
           OR ` + qualifiedTypeSQL("m.qualified_name", "ed", "ed.dst_name || '.' || ed.dst_name") + `)
          AND (ef.language NOT IN ('csharp','java') OR m.file_id = ed.file_id OR ed.dst_recv <> '' OR ed.rooted
               OR NOT ` + localConstructionSQL + `)
          AND ((m.kind = 'constructor' AND m.dispatch <> 'static')
              OR (m.kind = 'function' AND ef.language IN ` + languageListSQL(webLanguages) + `)))
       OR (ed.syntax <> 'new' AND ed.rooted=0 AND m.kind IN ('method','function') AND m.dispatch NOT GLOB 'explicit:*'
              AND (ed.dst_recv = '' OR m.dispatch <> 'static')
              AND (ed.syntax <> 'type_hint' OR (ef.language = 'csharp' AND m.dispatch = 'extension'))
              AND (ed.syntax <> 'member' OR (m.kind = 'method' AND m.dispatch <> 'associated'))
              AND (ed.syntax <> 'path' OR m.kind = 'function')
              AND (ef.language NOT IN ('csharp','go','java','php') OR ed.dst_recv = '' OR m.dispatch = 'extension'
                   OR NOT EXISTS (
                       SELECT 1 FROM recv_types rt
                        WHERE rt.edge_id=ed.id AND rt.type_name <> 'dynamic'))
              AND NOT (m.kind = 'method' AND ed.syntax <> 'member' AND ed.dst_recv = '' AND ef.language IN ` + noBareMethodSQL + `)) )`
