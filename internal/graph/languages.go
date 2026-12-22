package graph

import (
	"slices"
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
	lang, name string
	qualifier  string
	syntax     string
	bare       bool
	bound      bool
}

// targets is the full-index equivalent of fallbackTargetSQL. A constructor
// has different possible callees than an ordinary call with the same spelling.
// Bare calls and qualified calls can also have distinct target sets.
func (k fallbackKey) targets(nodes []*resolveNode, files map[string]fileInfo) []*resolveNode {
	var eligible []*resolveNode
	for _, m := range nodes {
		if !sameLangFamily(k.lang, files[m.fileID].lang) || !k.matches(m) {
			continue
		}
		if len(eligible) == maxFallbackTargets {
			return nil
		}
		eligible = append(eligible, m)
	}
	return eligible
}

func (k fallbackKey) matches(m *resolveNode) bool {
	if k.syntax == "new" {
		if k.qualifier != "" && !hasQualifiedSuffix(m.qn, k.qualifier+"."+k.name+"."+k.name) {
			return false
		}
		return m.kind == "constructor" || m.kind == "function" && isWebLang(k.lang)
	}
	if m.kind == "constructor" || !k.bare && m.dispatch == "static" {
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
	if k.bound && k.lang == "csharp" && m.dispatch != "extension" {
		return false
	}
	return m.kind != "method" || !k.bare || !slices.Contains(noBareMethods, k.lang)
}

// The Go counterpart of qualifiedSuffixSQL.
func hasQualifiedSuffix(name, suffix string) bool {
	return name == suffix || strings.HasSuffix(name, "."+suffix)
}

// The incremental counterpart of buildReceiverTypes. All strategies match
// the call site itself, including top-level calls without an enclosing node.
const receiverInScope = `tb.file_id = ed.file_id AND tb.name = ed.dst_recv
       AND tb.scope_start_byte <= ed.start_byte AND ed.start_byte < tb.scope_end_byte
       AND NOT EXISTS (
         SELECT 1 FROM type_bindings inner_tb
          WHERE inner_tb.file_id = tb.file_id AND inner_tb.name = tb.name
            AND inner_tb.scope_start_byte <= ed.start_byte AND ed.start_byte < inner_tb.scope_end_byte
            AND (inner_tb.scope_start_byte > tb.scope_start_byte OR
                 (inner_tb.scope_start_byte = tb.scope_start_byte AND inner_tb.scope_end_byte < tb.scope_end_byte)))`

// Use exactly the same predicate to count eligible targets and to rank them.
var fallbackTargetSQL = `m.name = ed.dst_name AND m.local_end_byte = 0 AND ` + sameFamilySQL + `
    AND ( (ed.syntax = 'new' AND (ef.language <> 'csharp' OR ed.dst_recv = ''
           OR ` + qualifiedSuffixSQL("m.qualified_name", "ed.dst_recv || '.' || ed.dst_name || '.' || ed.dst_name") + `)
          AND (m.kind = 'constructor'
              OR (m.kind = 'function' AND ef.language IN ` + languageListSQL(webLanguages) + `)))
       OR (ed.syntax <> 'new' AND m.kind IN ('method','function')
              AND (ed.dst_recv = '' OR m.dispatch <> 'static')
              AND (ed.syntax <> 'type_hint' OR (ef.language = 'csharp' AND m.dispatch = 'extension'))
              AND (ed.syntax <> 'member' OR (m.kind = 'method' AND m.dispatch <> 'associated'))
              AND (ed.syntax <> 'path' OR m.kind = 'function')
              AND (ef.language <> 'csharp' OR ed.dst_recv = '' OR m.dispatch = 'extension'
                   OR NOT EXISTS (
                       SELECT 1 FROM type_bindings tb
                        WHERE ` + receiverInScope + ` AND tb.type_name <> 'dynamic'))
              AND NOT (m.kind = 'method' AND ed.syntax <> 'member' AND ed.dst_recv = '' AND ef.language IN ` + noBareMethodSQL + `)) )`
