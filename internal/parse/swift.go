package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func swiftType(n *sitter.Node) *sitter.Node {
	for n != nil && n.Kind() == "optional_type" {
		n = n.NamedChild(0)
	}
	if n == nil || n.Kind() != "user_type" {
		return n
	}
	var last *sitter.Node
	for i, k := uint(0), n.NamedChildCount(); i < k; i++ {
		if child := n.NamedChild(i); child.Kind() == "type_identifier" {
			last = child
		}
	}
	return last
}

func swiftBindingScope(name *sitter.Node) uint {
	if p := name.Parent(); p != nil && p.Kind() == "pattern" {
		if decl := p.Parent(); decl != nil {
			if body := decl.Parent(); body != nil && (body.Kind() == "class_body" || body.Kind() == "enum_class_body") {
				return body.StartByte()
			}
		}
	}
	return name.StartByte()
}

func (f *extraction) swiftDefinition(m *match, s *Symbol) {
	switch s.Kind {
	case "class":
		// The grammar uses one declaration node for all nominal types.
		switch f.text(m.node.ChildByFieldName("declaration_kind")) {
		case "struct":
			s.Kind = "struct"
		case "enum":
			s.Kind = "enum"
		case "extension":
			s.Kind = "impl"
			f.setName(s, swiftType(m.name))
		}
	case "function":
		if p := m.node.Parent(); p != nil && (p.Kind() == "class_body" || p.Kind() == "enum_class_body") {
			s.Kind = "method"
		}
	}
}

func (f *extraction) swiftReference(m *match, e *Edge) {
	if m.typ != nil {
		typ := swiftType(m.typ)
		e.DstName = f.text(typ)
		e.pointAt(typ)
	}
	if e.Recv == "self" {
		e.Recv = "this"
	} else {
		e.Recv = strings.TrimPrefix(e.Recv, "self.")
	}
}
