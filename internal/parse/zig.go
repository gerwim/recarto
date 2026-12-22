package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

func zigDefinition(n *sitter.Node, s *Symbol) {
	if s.Kind == "function" {
		if p := n.Parent(); p != nil {
			switch p.Kind() {
			case "struct_declaration", "union_declaration", "enum_declaration", "opaque_declaration":
				s.Kind = "method"
			}
		}
	}
}

func (f *extraction) zigType(n *sitter.Node) string {
	for n != nil {
		switch n.Kind() {
		case "identifier":
			return f.text(n)
		case "field_expression":
			n = n.ChildByFieldName("member")
		case "pointer_type", "nullable_type":
			n = n.NamedChild(0)
		default:
			return ""
		}
	}
	return ""
}
