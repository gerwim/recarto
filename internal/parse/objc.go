package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// An Objective-C selector includes every label and colon. Only method
// fields label a message. Other direct identifiers can be its arguments.
func (f *extraction) objcSelector(n *sitter.Node) string {
	var name strings.Builder
	message := n.Kind() == "message_expression"
	for i, k := uint(0), n.ChildCount(); i < k; i++ {
		if message && n.FieldNameForChild(uint32(i)) != "method" {
			continue
		}
		child := n.Child(i)
		if child.Kind() != "identifier" {
			continue
		}
		name.WriteString(f.text(child))
		if next := n.Child(i + 1); next != nil && (next.Kind() == ":" || next.Kind() == "method_parameter") {
			name.WriteByte(':')
		}
	}
	return name.String()
}

func (f *extraction) objcDefinition(m *match, s *Symbol) *sitter.Node {
	switch m.node.Kind() {
	case "method_declaration", "method_definition":
		s.Name = f.objcSelector(m.node)
		if p := m.node.Parent(); p != nil && p.Kind() == "protocol_declaration" {
			s.Kind = "method"
		}
		return m.node
	default:
		return f.cDefinition(m, s)
	}
}

func (f *extraction) objcReference(m *match, e *Edge) {
	if m.node.Kind() != "message_expression" {
		f.cReference(m, e)
		return
	}
	e.DstName = f.objcSelector(m.node)
	if e.Recv == "self" {
		e.Recv = "this"
	}
}
