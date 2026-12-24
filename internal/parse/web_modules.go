package parse

import (
	"bytes"
	"maps"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// An import at the top level and an explicit export on the other side
// are independent pieces of evidence. Resolution checks the file path in
// the current worktree. Neither stage loads modules or evaluates code.
type webModule struct {
	skipped     bindingRanges
	typeExports []string
	imports     map[string]webImport
	functions   map[string]webFunction
	exports     map[string]webExport
	changed     map[string]bool
}

type webImport struct {
	module, name string
	typeOnly     bool
	shadowed     bindingRanges
	at           uint
}

type webFunction struct {
	at    uint
	index int
}

// An empty module refers to a local binding. An empty name marks an
// unsupported or duplicate export, which cannot supply a call target.
type webExport struct{ module, name string }

// Keep a CommonJS value distinct from every ES export. The grammar
// accepts only identifier names for the ES bindings recorded here.
const commonJS = "module.exports"

// The grammar accepts identifiers here, so * cannot be confused with a
// named binding. Only explicit namespace exports supply this marker.
const webNamespace = "*"

// MayReexport screens unchanged files during the script binding upgrade.
// Both supported forms have a 'from' clause and an 'export { ... }' or
// 'export default ...' statement. A comment or non-ASCII separator after
// the keyword warrants checking the syntax tree as well.
func MayReexport(src []byte) bool {
	if !bytes.Contains(src, []byte("from")) {
		return false
	}
	for {
		_, rest, found := bytes.Cut(src, []byte("export"))
		if !found {
			return false
		}
		src = bytes.TrimLeft(rest, " \t\r\n\v\f")
		if len(src) > 0 && (src[0] == '{' || src[0] == '/' || src[0] >= 0x80 || bytes.HasPrefix(src, []byte("default"))) {
			return true
		}
	}
}

func webImports(root *sitter.Node, src []byte) *webModule {
	if root.Kind() != "program" || !bytes.Contains(src, []byte("import")) &&
		!bytes.Contains(src, []byte("export")) && !bytes.Contains(src, []byte("require")) {
		return nil
	}
	m := &webModule{
		imports:   make(map[string]webImport),
		functions: make(map[string]webFunction),
		exports:   make(map[string]webExport),
		changed:   make(map[string]bool),
	}
	for i, count := uint(0), root.NamedChildCount(); i < count; i++ {
		s := root.NamedChild(i)
		if s.HasError() {
			if !isolatedDeclaration(s) {
				return nil
			}
			m.skipped = append(m.skipped, bindingRangeOf(s))
			continue
		}
		switch s.Kind() {
		case "import_statement":
			m.importClause(s, src)
		case "export_statement":
			m.exportClause(s, src)
		case "function_declaration", "generator_function_declaration", "lexical_declaration":
			m.declaration(s, src, nil)
		}
	}
	return m
}

func relativeScript(src []byte, source *sitter.Node) string {
	if source == nil || source.Kind() != "string" {
		return ""
	}
	path := unquoteImport(source.Utf8Text(src))
	relative := strings.HasPrefix(path, "./") || strings.HasPrefix(path, "../")
	if !relative || strings.ContainsAny(path, "\\?#%\x00") {
		return ""
	}
	return path
}

func (m *webModule) addImport(src []byte, local, source *sitter.Node, name string, typeOnly bool) {
	if local == nil || local.Kind() != "identifier" {
		return
	}
	key := local.Utf8Text(src)
	path := relativeScript(src, source)
	_, exists := m.imports[key]
	if exists || path == "" {
		m.changed[key] = true
		return
	}
	m.imports[key] = webImport{module: path, name: name, at: local.StartByte(), typeOnly: typeOnly}
}

func (m *webModule) importClause(n *sitter.Node, src []byte) {
	clause := namedChildOfKind(n, "import_clause")
	if clause == nil {
		return
	}
	source := n.ChildByFieldName("source")
	typeOnly := hasChild(n, "type")
	if ns := namedChildOfKind(clause, "namespace_import"); ns != nil {
		m.addImport(src, namedChildOfKind(ns, "identifier"), source, webNamespace, typeOnly)
	}
	if local := namedChildOfKind(clause, "identifier"); local != nil {
		m.addImport(src, local, source, "default", typeOnly)
	}
	names := namedChildOfKind(clause, "named_imports")
	if names == nil {
		return
	}
	for i, count := uint(0), names.NamedChildCount(); i < count; i++ {
		spec := names.NamedChild(i)
		name := spec.ChildByFieldName("name")
		// The JavaScript grammar uses a keyword for default, TypeScript an identifier.
		if name == nil || (name.Kind() != "identifier" && name.Kind() != "default") {
			continue
		}
		local := spec.ChildByFieldName("alias")
		if local == nil {
			local = name
		}
		m.addImport(src, local, source, name.Utf8Text(src), typeOnly || hasChild(spec, "type"))
	}
}

func (m *webModule) export(name, local string) {
	m.publish(name, webExport{name: local})
}

func (m *webModule) publish(name string, binding webExport) {
	if _, seen := m.exports[name]; seen {
		binding = webExport{}
	}
	m.exports[name] = binding
}

func (m *webModule) exportClause(n *sitter.Node, src []byte) {
	if hasChild(n, "type") {
		return
	}
	if d := n.ChildByFieldName("declaration"); d != nil {
		m.declaration(d, src, n)
		m.exportedType(n, src, "")
		return
	}
	if v := n.ChildByFieldName("value"); v != nil && v.Kind() == "identifier" && hasChild(n, "default") {
		m.export("default", v.Utf8Text(src))
		return
	}
	if ns := namedChildOfKind(n, "namespace_export"); ns != nil {
		name := namedChildOfKind(ns, "identifier")
		module := relativeScript(src, n.ChildByFieldName("source"))
		if name != nil && module != "" {
			m.publish(name.Utf8Text(src), webExport{module: module, name: webNamespace})
		}
		return
	}
	if clause := namedChildOfKind(n, "export_clause"); clause != nil {
		source := n.ChildByFieldName("source")
		module := relativeScript(src, source)
		for i, count := uint(0), clause.NamedChildCount(); i < count; i++ {
			spec := clause.NamedChild(i)
			name := spec.ChildByFieldName("name")
			if name == nil || (name.Kind() != "identifier" && name.Kind() != "default") || hasChild(spec, "type") {
				continue
			}
			alias := spec.ChildByFieldName("alias")
			if alias == nil {
				alias = name
			}
			if alias.Kind() == "identifier" || alias.Kind() == "default" {
				binding := webExport{module: module, name: name.Utf8Text(src)}
				if source != nil && module == "" {
					binding.name = ""
				}
				m.publish(alias.Utf8Text(src), binding)
			}
		}
	}
}

// Only named top-level implementations can supply a declaration byte.
// A type signature, mutable assignment or re-export cannot prove a body.
func (m *webModule) declaration(n *sitter.Node, src []byte, export *sitter.Node) {
	function := func(node *sitter.Node) {
		if node == nil || node.Kind() != "identifier" {
			return
		}
		local := node.Utf8Text(src)
		if _, ok := m.functions[local]; ok {
			m.changed[local] = true
		}
		m.functions[local] = webFunction{at: node.StartByte(), index: -1}
		if export != nil {
			name := local
			if hasChild(export, "default") {
				name = "default"
			}
			m.export(name, local)
		}
	}
	switch n.Kind() {
	case "function_declaration", "generator_function_declaration":
		function(n.ChildByFieldName("name"))
	case "lexical_declaration":
		if !hasChild(n, "const") {
			return
		}
		for i, count := uint(0), n.NamedChildCount(); i < count; i++ {
			d := n.NamedChild(i)
			name, value := d.ChildByFieldName("name"), d.ChildByFieldName("value")
			if name == nil || value == nil {
				continue
			}
			switch value.Kind() {
			case "arrow_function", "function_expression", "generator_function":
				function(name)
			case "call_expression":
				callee, args := value.ChildByFieldName("function"), value.ChildByFieldName("arguments")
				if callee != nil && callee.Kind() == "identifier" && callee.Utf8Text(src) == "require" && args != nil && args.NamedChildCount() == 1 {
					m.addImport(src, name, args.NamedChild(0), commonJS, false)
				}
			}
		}
	}
}

// A lexical binding can hide an import in one function or block but
// leave calls outside it intact. If the enclosing scope is uncertain,
// suppress the binding for the entire file.
func webShadow(n *sitter.Node) *sitter.Node {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "assignment_pattern", "object_assignment_pattern", "pair_pattern", "required_parameter", "optional_parameter", "object_pattern", "array_pattern", "rest_pattern", "variable_declarator", "lexical_declaration":
			continue
		case "formal_parameters":
			return p.Parent()
		case "arrow_function", "catch_clause", "statement_block", "function_expression", "generator_function":
			return p
		default:
			return nil
		}
	}
	return nil
}

// Descend only into binding patterns, never into initializers or bodies.
func (m *webModule) binding(n *sitter.Node, write bool, src []byte) {
	if n == nil {
		return
	}
	switch n.Kind() {
	case "identifier", "shorthand_property_identifier_pattern":
		key := n.Utf8Text(src)
		if write || key == "require" || key == "module" {
			m.changed[key] = true
		}
		if imp, ok := m.imports[key]; ok && imp.at != n.StartByte() {
			if scope := webShadow(n); scope != nil {
				imp.shadowed = append(imp.shadowed, bindingRangeOf(scope))
				m.imports[key] = imp
			} else {
				m.changed[key] = true
			}
		}
		// A var declaration can replace a function in a CommonJS file.
		if f, ok := m.functions[key]; ok && f.at != n.StartByte() && ancestor(n, "variable_declaration") != nil {
			m.changed[key] = true
		}
	case "formal_parameters", "object_pattern", "array_pattern", "rest_pattern", "parenthesized_expression":
		for i, count := uint(0), n.NamedChildCount(); i < count; i++ {
			m.binding(n.NamedChild(i), write, src)
		}
	case "assignment_pattern", "object_assignment_pattern":
		m.binding(n.ChildByFieldName("left"), write, src)
	case "pair_pattern":
		m.binding(n.ChildByFieldName("value"), write, src)
	case "required_parameter", "optional_parameter":
		m.binding(n.ChildByFieldName("pattern"), write, src)
	case "with_statement":
		m.imports = nil
	case "member_expression", "subscript_expression":
		if write {
			m.commonJSExport(n, src)
		}
	}
}

// Recognize only a single top-level module.exports = identifier.
// An assignment through a subscript or conditional branch is ambiguous.
func (m *webModule) commonJSExport(n *sitter.Node, src []byte) {
	obj := n.ChildByFieldName("object")
	if obj == nil || obj.Kind() != "identifier" || obj.Utf8Text(src) != "module" {
		return
	}
	assign := n.Parent()
	if assign != nil && assign.Kind() == "assignment_expression" && n.Utf8Text(src) == commonJS {
		value, stmt := assign.ChildByFieldName("right"), assign.Parent()
		if value != nil && value.Kind() == "identifier" && stmt != nil && stmt.Kind() == "expression_statement" {
			if parent := stmt.Parent(); parent != nil && parent.Kind() == "program" {
				m.export(commonJS, value.Utf8Text(src))
				return
			}
		}
	}
	m.changed["module"] = true
}

func (m *webModule) finish(r *Result) {
	r.PackageNames = m.typeExports
	for i, s := range r.Symbols {
		switch s.Kind {
		case "function", "class", "enum", "namespace", "binding":
			imp, imported := m.imports[s.Name]
			switch {
			case s.Name == "require" || s.Name == "module":
				m.changed[s.Name] = true
			case imported && s.LocalEnd > s.LocalStart:
				imp.shadowed = append(imp.shadowed, bindingRange{s.LocalStart, s.LocalEnd})
				m.imports[s.Name] = imp
			case imported:
				m.changed[s.Name] = true
			}
		}
		if f, ok := m.functions[s.Name]; ok && s.Kind == "function" && s.NameByte == f.at {
			f.index = i
			m.functions[s.Name] = f
		}
	}
	_, moduleImport := m.imports["module"]
	_, requireImport := m.imports["require"]
	for _, name := range slices.Sorted(maps.Keys(m.exports)) {
		binding := m.exports[name]
		local := binding.name
		if local == "" {
			continue
		}
		if binding.module != "" {
			r.Reexports = append(r.Reexports, Reexport{Name: name, Module: binding.module, Target: local})
			continue
		}
		if m.changed[local] || name == commonJS && (m.changed["module"] || moduleImport || len(m.skipped) > 0) {
			continue
		}
		if f, ok := m.functions[local]; ok && f.index >= 0 {
			r.Exports = append(r.Exports, CallableExport{Symbol: f.index, Name: name})
		} else if imp, ok := m.imports[local]; ok && !imp.typeOnly && name != commonJS && imp.name != commonJS && imp.name != webNamespace && len(m.skipped) == 0 {
			r.Reexports = append(r.Reexports, Reexport{Name: name, Module: imp.module, Target: imp.name})
		}
	}
	for i := range r.Edges {
		call := &r.Edges[i]
		if call.Syntax == "qualified_type" {
			m.base(r, i)
			continue
		}
		if call.Kind != "calls" || call.Recv != "" || call.Syntax != "" || m.changed[call.DstName] {
			continue
		}
		imp, ok := m.imports[call.DstName]
		if !ok || imp.typeOnly || imp.name == webNamespace || imp.name == commonJS && (len(m.skipped) > 0 || requireImport || m.changed["require"] || call.StartByte < imp.at) {
			continue
		}
		if m.skipped.covers(call.StartByte) || imp.shadowed.covers(call.StartByte) {
			continue
		}
		r.Imported = append(r.Imported, ImportedCall{Edge: i, Module: imp.module, Name: imp.name})
	}
}
