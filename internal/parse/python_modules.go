package parse

import (
	"maps"
	"path"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// pyModuleInfo supplements the existing Python import and base-class
// analysis. Only unambiguous module-level bindings can identify calls in
// other files. Attribute receivers must be actual identifiers.
type pyModuleInfo struct {
	definitions  map[string]uint
	changed      map[string]bool
	shadowed     map[string]bindingRanges
	typeSites    map[string][]uint
	calls        []int
	pkg          bool
	lastWildcard uint
}

func pythonModule(root *sitter.Node, file string, r *Result) *pyModuleInfo {
	base := path.Base(file)
	pkg := base == "__init__.py" || base == "__init__.pyw"
	if root.HasError() {
		// An unreadable package initializer cannot prove the absence of an attribute.
		if pkg {
			r.PackageNames = []string{"*"}
		}
		return nil
	}
	return &pyModuleInfo{
		definitions: make(map[string]uint),
		typeSites:   make(map[string][]uint),
		changed:     make(map[string]bool),
		shadowed:    make(map[string]bindingRanges),
		pkg:         pkg,
	}
}

func directPythonImport(n *sitter.Node, file, from string) bool {
	stmt := n.Parent()
	if stmt == nil || (stmt.Kind() != "import_from_statement" && stmt.Kind() != "import_statement") {
		return false
	}
	if p := stmt.Parent(); p == nil || p.Kind() != "module" {
		return false
	}
	// A relative import cannot climb above the indexed source root.
	return len(from)-len(strings.TrimLeft(from, ".")) <= strings.Count(file, "/")+1
}

func (m *pyModuleInfo) declaration(n *sitter.Node, s *Symbol) {
	if (s.Kind == "function" || s.Kind == "class") && n.Parent() != nil && n.Parent().Kind() == "module" {
		if _, seen := m.definitions[s.Name]; seen {
			m.changed[s.Name] = true
		}
		m.definitions[s.Name] = s.NameByte
		return
	}
	m.shadow(s.Name, n)
}

// Python assigns the name to the nearest enclosing lexical scope,
// including calls earlier in the same function. Blocks do not introduce
// a new namespace. An explicit global declaration excludes the name.
func (m *pyModuleInfo) shadow(key string, n *sitter.Node) {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "function_definition", "lambda", "class_definition":
			m.shadowed[key] = append(m.shadowed[key], bindingRangeOf(p))
			return
		}
	}
	m.changed[key] = true
}

func (m *pyModuleInfo) binding(n *sitter.Node, src []byte) {
	if n == nil {
		return
	}
	switch n.Kind() {
	case "identifier":
		m.shadow(n.Utf8Text(src), n)
	case "global_statement", "nonlocal_statement":
		for i, count := uint(0), n.NamedChildCount(); i < count; i++ {
			m.changed[n.NamedChild(i).Utf8Text(src)] = true
		}
	case "wildcard_import":
		m.lastWildcard = max(m.lastWildcard, n.EndByte())
		m.changed["*"] = true
	case "default_parameter", "typed_default_parameter":
		m.binding(n.ChildByFieldName("name"), src)
	case "typed_parameter":
		m.binding(n.NamedChild(0), src)
	case "parameters", "lambda_parameters", "list_splat_pattern", "dictionary_splat_pattern", "as_pattern_target",
		"tuple_pattern", "list_pattern", "pattern_list", "delete_statement", "expression_list", "tuple", "list", "parenthesized_expression",
		"case_pattern", "dotted_name", "splat_pattern", "class_pattern", "dict_pattern", "union_pattern", "keyword_pattern", "as_pattern":
		for i, count := uint(0), n.NamedChildCount(); i < count; i++ {
			m.binding(n.NamedChild(i), src)
		}
	}
}

func (m *pyModuleInfo) finish(r *Result, names map[string][]pyBinding) {
	if m.pkg {
		members := maps.Clone(m.changed)
		for name := range m.definitions {
			members[name] = true
		}
		for name := range names {
			members[name] = true
		}
		if members["__getattr__"] {
			members["*"] = true
		}
		r.PackageNames = slices.Sorted(maps.Keys(members))
	}
	// Base lookup needs every nested class. Module lookup runs after
	// that pass and can discard local classes here. Their enclosing
	// scopes still shadow the import at the specific sites they cover.
	for name, bindings := range names {
		names[name] = slices.DeleteFunc(bindings, func(b pyBinding) bool { return b.class && b.scope != 0 })
	}
	// A wildcard import may replace a preceding function. Keep that
	// declaration as a possible target without treating it as proven.
	for i, s := range r.Symbols {
		if m.changed[s.Name] {
			continue
		}
		// Classes introduce one entry in names for base-class lookup.
		// An import, second declaration or wildcard defeats that proof.
		if s.Kind == "class" {
			if len(names[s.Name]) != 1 || m.lastWildcard != 0 {
				continue
			}
		} else if s.Kind != "function" || len(names[s.Name]) != 0 {
			continue
		}
		if at, ok := m.definitions[s.Name]; ok && at == s.NameByte {
			r.Exports = append(r.Exports, CallableExport{Symbol: i, Name: s.Name, Uncertain: m.lastWildcard > at})
		}
	}
	// Do not infer the origin of calls in a module with wildcard imports.
	if m.lastWildcard != 0 {
		return
	}
	m.importedTypes(r, names)
	for _, i := range m.calls {
		call := &r.Edges[i]
		key := call.Recv
		if key == "" {
			key = call.DstName
		}
		options := names[key]
		if len(options) != 1 || m.changed[key] || m.shadowed[key].covers(call.StartByte) {
			continue
		}
		if _, declared := m.definitions[key]; declared {
			continue
		}
		b := options[0]
		if !b.direct || b.class || b.at >= call.StartByte {
			continue
		}
		target := ImportedCall{Edge: i, Module: b.module, Name: b.name}
		if call.Recv != "" {
			target.Name = call.DstName
			if b.name != "" {
				target.Module = strings.TrimPrefix(b.module+"."+b.name, ".")
				target.ThroughPackage = true
			}
		}
		if target.Name != "" {
			r.Imported = append(r.Imported, target)
		}
	}
}

// The graph groups receiver types by their local spelling. Narrow that
// spelling only when every occurrence is a direct, unshadowed reference.
// This also excludes types inferred indirectly through self attributes.
func (m *pyModuleInfo) importedTypes(r *Result, names map[string][]pyBinding) {
	if len(m.typeSites) == 0 {
		return
	}
	counts := make(map[string]int)
	for _, b := range r.Bindings {
		counts[b.TypeName]++
	}
	for _, name := range slices.Sorted(maps.Keys(m.typeSites)) {
		sites := m.typeSites[name]
		if len(sites) != counts[name] || len(names[name]) != 1 || m.changed[name] {
			continue
		}
		b := names[name][0]
		if !b.direct || b.class || b.name == "" || b.module == "" {
			continue
		}
		if _, declared := m.definitions[name]; declared {
			continue
		}
		if slices.ContainsFunc(sites, func(at uint) bool { return b.at >= at || m.shadowed[name].covers(at) }) {
			continue
		}
		r.ImportedTypes = append(r.ImportedTypes, ImportedType{Local: name, Module: b.module, Name: b.name})
	}
}
