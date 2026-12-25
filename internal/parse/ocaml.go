package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

func ocamlDefinition(n *sitter.Node, s *Symbol) *sitter.Node {
	switch n.Kind() {
	case "let_binding":
		body := n.ChildByFieldName("body")
		if hasChild(n, "parameter") || body != nil && (body.Kind() == "fun_expression" || body.Kind() == "function_expression") {
			s.Kind = "function"
		}
	case "module_binding", "class_binding", "class_type_binding", "type_binding":
	default:
		return n
	}
	// Preserve the leading let/module/type for a single binding. Mutually
	// recursive groups use individual spans so calls keep the correct owner.
	if p := n.Parent(); p != nil && singleDeclaration(p) {
		return p
	}
	return n
}

func ocamlReference(m *match, e *Edge) {
	switch m.reference {
	case "module", "variant":
		// Avoid a redundant module edge for open, and a self-reference
		// when a polymorphic variant introduces a new tag.
		if p := m.node.Parent(); p != nil && (p.Kind() == "open_module" || p.Kind() == "tag_specification") {
			e.DstName = ""
		}
	case "operator":
		// Application operators already have an edge to the callee.
		// Exclude ubiquitous built-ins from the user-defined operator graph.
		switch e.DstName {
		case "|>", "@@", "+", "-", "*", "/", "+.", "-.", "*.", "/.", "=", "<>", "<", ">", "<=", ">=", "&&", "||", "::", "^", "@", ":=", "!", "mod":
			e.DstName = ""
		default:
			e.Kind = "calls"
		}
	}
}
