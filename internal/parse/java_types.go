package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Only retain type spellings, never argument text or literal values.
// Array rank matters even when dimensions appear after the name.
func (f *extraction) javaDeclaredType(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	switch n.Kind() {
	case "array_type":
		element := n.ChildByFieldName("element")
		if element == nil || element.Kind() == "array_type" {
			return ""
		}
		if base := f.javaDeclaredType(element); base != "" {
			return base + javaDimensions(n)
		}
		return ""
	case "integral_type", "floating_point_type", "boolean_type":
		return f.text(n)
	case "type_identifier", "generic_type", "scoped_type_identifier":
		return f.text(jvmType(n))
	}
	return ""
}

func javaDimensions(n *sitter.Node) string {
	var rank int
	for i, k := uint(0), n.NamedChildCount(); i < k; i++ {
		child := n.NamedChild(i)
		switch child.Kind() {
		case "dimensions_expr":
			rank++
		case "dimensions":
			for j, count := uint(0), child.ChildCount(); j < count; j++ {
				if child.Child(j).Kind() == "[" {
					rank++
				}
			}
		}
	}
	return strings.Repeat("[]", rank)
}

func (f *extraction) javaParameter(item *sitter.Node) Parameter {
	var typ string
	if item.Kind() == "spread_parameter" {
		for i, k := uint(0), item.NamedChildCount(); i < k; i++ {
			if name := f.javaDeclaredType(item.NamedChild(i)); name != "" {
				typ = name + "[]"
				break
			}
		}
		item = namedChildOfKind(item, "variable_declarator")
		if item == nil {
			return Parameter{}
		}
	} else {
		typ = f.javaDeclaredType(item.ChildByFieldName("type"))
		if typ != "" {
			typ += javaDimensions(item)
		}
	}
	p := Parameter{Name: f.text(item.ChildByFieldName("name"))}
	if typ != "" {
		p.Types = []TypeName{{Name: typ}}
	}
	return p
}

// Do not look through the boundary of a nested class or infer a
// variable's type from its spelling.
func (f *extraction) javaVariableType(arg *sitter.Node) string {
	name := f.text(arg)
	start, end := arg.StartByte(), arg.EndByte()
	for i := len(f.Symbols) - 1; i >= 0; i-- {
		s := &f.Symbols[i]
		if s.StartByte >= start || s.EndByte <= end {
			continue
		}
		if s.Kind != "method" && s.Kind != "constructor" {
			return ""
		}
		if typ := f.localArgumentType(name, arg, s.StartByte); typ != "" {
			return typ
		}
		if s.Parameters != nil {
			for _, p := range s.Parameters.Items {
				if p.Name == name && len(p.Types) > 0 {
					return p.Types[0].Name
				}
			}
		}
		break
	}
	return ""
}

func (f *extraction) javaArgumentType(n *sitter.Node, depth int) string {
	if n == nil || depth >= 16 {
		return ""
	}
	if n.Kind() == "unary_expression" {
		n = n.ChildByFieldName("operand")
		if n == nil || !strings.HasSuffix(n.Kind(), "_literal") {
			return ""
		}
		if n.Kind() == "character_literal" {
			return "int"
		}
	}
	switch n.Kind() {
	case "identifier":
		return f.javaVariableType(n)
	case "array_access":
		if base, ok := strings.CutSuffix(f.javaArgumentType(n.ChildByFieldName("array"), depth+1), "[]"); ok {
			return base
		}
	case "field_access":
		if f.text(n.ChildByFieldName("field")) == "length" && strings.HasSuffix(f.javaArgumentType(n.ChildByFieldName("object"), depth+1), "[]") {
			return "int"
		}
	case "parenthesized_expression":
		if n.NamedChildCount() == 1 {
			return f.javaArgumentType(n.NamedChild(0), depth+1)
		}
	case "string_literal":
		return "String"
	case "character_literal":
		return "char"
	case "true", "false":
		return "boolean"
	case "decimal_integer_literal", "hex_integer_literal", "octal_integer_literal", "binary_integer_literal":
		if suffix := f.src[n.EndByte()-1]; suffix == 'l' || suffix == 'L' {
			return "long"
		}
		return "int"
	case "decimal_floating_point_literal", "hex_floating_point_literal":
		if suffix := f.src[n.EndByte()-1]; suffix == 'f' || suffix == 'F' {
			return "float"
		}
		return "double"
	case "object_creation_expression", "cast_expression":
		return f.javaDeclaredType(n.ChildByFieldName("type"))
	case "array_creation_expression":
		if typ := f.javaDeclaredType(n.ChildByFieldName("type")); typ != "" {
			return typ + javaDimensions(n)
		}
	}
	return ""
}

// Keep argument hints inside the declaring block or loop. An
// explicit type also supplies evidence when the local is passed to a
// method, including primitive and array types with no receiver binding.
func (f *extraction) javaBinding(m *match, b *TypeBinding) {
	if m.typ == nil {
		return
	}
	if m.typ.Kind() == "type_identifier" {
		b.TypeName = f.javaTypeBound(m.typ, b.TypeName)
	}
	hint := *b
	decl := m.binding.Parent()
	if decl == nil {
		return
	}
	var scope *sitter.Node
	switch decl.Kind() {
	case "variable_declarator":
		group := decl.Parent()
		if group == nil || group.Kind() != "local_variable_declaration" {
			return
		}
		scope = group.Parent()
		if scope == nil {
			return
		}
		switch scope.Kind() {
		case "block", "constructor_body", "for_statement":
		default:
			return
		}
		localBinding(&hint, decl, scope)
	case "enhanced_for_statement":
		scope = decl.ChildByFieldName("body")
		if scope == nil {
			return
		}
		hint.StartByte, hint.ScopeEnd = scope.StartByte(), scope.EndByte()
	default:
		return
	}
	if hint.ScopeEnd <= hint.StartByte || m.typ.HasError() {
		return
	}
	typ := f.javaDeclaredType(m.typ)
	if typ == "" || typ == "var" {
		return
	}
	hint.TypeName = typ + javaDimensions(decl)
	f.rememberOverloadHint(hint)
}
