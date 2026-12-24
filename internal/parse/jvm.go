package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// jvmType peels generic and qualified types without turning an argument
// (Item in pkg.Reader<Item>) into a second receiver or supertype.
func jvmType(n *sitter.Node) *sitter.Node {
	for n != nil {
		switch n.Kind() {
		case "identifier", "type_identifier":
			return n
		case "generic_type", "nullable_type":
			n = n.NamedChild(0)
		case "user_type", "stable_type_identifier", "scoped_type_identifier":
			var last *sitter.Node
			for i, k := uint(0), n.NamedChildCount(); i < k; i++ {
				c := n.NamedChild(i)
				if c.Kind() == "identifier" || c.Kind() == "type_identifier" {
					last = c
				}
			}
			n = last
		default:
			return nil
		}
	}
	return nil
}

func (f *extraction) jvmDefinition(n *sitter.Node, s *Symbol) {
	if f.Language == "java" {
		s.Parameters = f.javaParameters(n, s)
	}
	switch s.Kind {
	case "namespace":
		// Scala also has braced packages. Their children already get the
		// prefix by containment, and the next package starts a new scope.
		s.FileScoped = n.ChildByFieldName("body") == nil
	case "function":
		if p := n.Parent(); p != nil {
			switch p.Kind() {
			case "template_body", "class_body", "enum_class_body", "enum_body":
				s.Kind = "method"
			}
		}
	case "class":
		if f.Language == "kotlin" && hasChild(n, "enum_class_body") {
			s.Kind = "enum"
		}
	}
}

func (f *extraction) jvmReference(m *match, e *Edge) {
	if m.typ != nil {
		typ := jvmType(m.typ)
		e.DstName = f.text(typ)
		e.pointAt(typ)
		if f.Language == "java" {
			if qualified := f.javaTypeName(m.typ); qualified != e.DstName {
				e.Recv = strings.TrimSuffix(qualified, "."+e.DstName)
			}
		}
	}
	if f.Language == "java" && e.Kind == "calls" && e.DstName != "" {
		e.ArgCount = f.javaArguments(m.node)
	}
	e.Recv = strings.TrimPrefix(e.Recv, "this.")
}
