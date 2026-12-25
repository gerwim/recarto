package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

func (f *extraction) juliaReference(m *match, e *Edge) {
	if m.typ != nil {
		e.DstName = f.text(juliaName(m.typ))
	} else if m.reference == "call" && juliaSignature(m.node) {
		e.DstName = "" // the function head is a declaration
	}
}

// Julia type heads can be parameterized, qualified or subtyped. In
// Shape{T} <: Base{T}, both Shape and Base are names, T is not a base.
func juliaName(n *sitter.Node) *sitter.Node {
	for n != nil {
		switch n.Kind() {
		case "identifier", "operator":
			return n
		case "field_expression":
			n = n.NamedChild(1)
		case "parametrized_type_expression", "type_head", "binary_expression":
			n = n.NamedChild(0)
		default:
			return nil
		}
	}
	return nil
}

// Follow the head of long and assignment-form definitions through return
// annotations and where clauses. A typed assignment alone is not a function.
func (f *extraction) juliaDefinition(m *match, s *Symbol) bool {
	n := m.name
	if s.Kind == "module" {
		return true
	}
	if s.Kind == "function" || s.Kind == "macro" {
		for n != nil && (n.Kind() == "signature" || n.Kind() == "where_expression" || n.Kind() == "typed_expression") {
			n = n.NamedChild(0)
		}
		if n == nil || n.Kind() != "call_expression" {
			return false
		}
		n = n.NamedChild(0)
		if n != nil && n.Kind() == "field_expression" {
			s.RecvType = f.text(n.ChildByFieldName("value"))
		}
	}
	return f.setName(s, juliaName(n))
}

func juliaSignature(n *sitter.Node) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "signature":
			return true
		case "assignment":
			return p.NamedChild(0).Id() == n.Id()
		case "where_expression", "typed_expression":
			if p.NamedChild(0).Id() != n.Id() {
				return false
			}
			n = p
		default:
			return false
		}
	}
	return false
}
