package parse

import (
	"bytes"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// A base may contain spaces and comments between the members of its
// namespace. Keep only the identifiers. An expression such as get().Base
// has no known prefix and must not resolve as an unqualified Base.
func webQualifier(n *sitter.Node, src []byte) string {
	var names []string
	for n != nil {
		switch n.Kind() {
		case "identifier":
			if len(names) == 0 {
				return n.Utf8Text(src)
			}
			names = append(names, n.Utf8Text(src))
			slices.Reverse(names)
			return strings.Join(names, ".")
		case "nested_identifier", "member_expression":
			property := n.ChildByFieldName("property")
			if property == nil || property.Kind() != "property_identifier" {
				return ""
			}
			names = append(names, property.Utf8Text(src))
			n = n.ChildByFieldName("object")
		case "parenthesized_expression":
			n = n.NamedChild(0)
		default:
			return ""
		}
	}
	return ""
}

// MayHaveWebBases screens unchanged files before parsing. Include
// comments and unusual separators so they cannot hide a type export.
func MayHaveWebBases(src []byte) bool {
	if bytes.IndexByte(src, '.') >= 0 && (bytes.Contains(src, []byte("extends")) || bytes.Contains(src, []byte("implements"))) {
		return true
	}
	for {
		_, rest, found := bytes.Cut(src, []byte("export"))
		if !found {
			return false
		}
		src = bytes.TrimLeft(rest, " \t\r\n\v\f")
		if len(src) > 0 && (src[0] == '/' || src[0] >= 0x80 || src[0] == '*' || src[0] == '@' ||
			bytes.HasPrefix(src, []byte("class")) || bytes.HasPrefix(src, []byte("interface")) ||
			bytes.HasPrefix(src, []byte("abstract")) || bytes.HasPrefix(src, []byte("namespace"))) {
			return true
		}
	}
}

// HasWebBases reports whether the previous graph lacks any of the
// script's type exports, namespace exports or base qualifiers.
func (r Result) HasWebBases() bool {
	switch r.Language {
	case "javascript", "typescript", "tsx", "vue", "svelte":
		return len(r.PackageNames) > 0 || slices.ContainsFunc(r.Edges, func(e Edge) bool {
			return e.Syntax == "qualified_type" || e.Syntax == "module_base"
		}) || slices.ContainsFunc(r.Reexports, func(re Reexport) bool { return re.Target == webNamespace })
	}
	return false
}

// Require an explicit, named export. Within an exported TypeScript
// namespace the member itself must be exported as well.
func (m *webModule) exportedType(stmt *sitter.Node, src []byte, prefix string) {
	if stmt.Kind() != "export_statement" || hasChild(stmt, "default") {
		return
	}
	d := stmt.ChildByFieldName("declaration")
	if d == nil {
		return
	}
	name := d.ChildByFieldName("name")
	if name == nil || name.Kind() != "identifier" && name.Kind() != "type_identifier" {
		return
	}
	switch d.Kind() {
	case "interface_declaration", "class_declaration", "abstract_class_declaration":
		m.typeExports = append(m.typeExports, prefix+name.Utf8Text(src))
	case "internal_module":
		body := d.ChildByFieldName("body")
		if prefix != "" || body == nil {
			return
		}
		prefix = name.Utf8Text(src) + "."
		for i, count := uint(0), body.NamedChildCount(); i < count; i++ {
			m.exportedType(body.NamedChild(i), src, prefix)
		}
	}
}

// Once the qualifier is an imported value, a declaration with the same
// qualified name elsewhere is not evidence. Keep shadowed, external and
// incomplete imports unresolved. Only one namespace is followed.
func (m *webModule) base(r *Result, index int) {
	e := &r.Edges[index]
	name, _, nested := strings.Cut(e.Recv, ".")
	imp, imported := m.imports[name]
	if !imported && !m.changed[name] {
		return
	}
	e.Syntax = "module_base"
	if !imported || nested || m.changed[name] || imp.name == commonJS || m.skipped.covers(e.StartByte) || imp.shadowed.covers(e.StartByte) {
		return
	}
	// A class needs a runtime value in extends. Only implements and
	// interface inheritance can use an erased import.
	if imp.typeOnly && e.Kind == "extends" && !slices.ContainsFunc(r.Symbols, func(s Symbol) bool {
		return s.Kind == "interface" && s.StartByte <= e.StartByte && e.StartByte < s.EndByte
	}) {
		return
	}
	ns := imp.name
	if ns == webNamespace {
		ns = ""
	}
	r.ImportedBases = append(r.ImportedBases, ImportedBase{Edge: index, Module: imp.module, Namespace: ns})
}
