package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

func (f *extraction) erlangDefinition(m *match, s *Symbol) []*sitter.Node {
	s.Name = unquoteImport(s.Name)
	s.FileScoped = s.Kind == "module"
	n := m.node
	if s.Kind != "function" {
		return []*sitter.Node{n}
	}

	// Each clause has its own fun_decl. A semicolon continues a function
	// and a period terminates it, even when the next arity has the same name.
	if prev := erlangSibling(n.PrevNamedSibling(), false); continuesFunction(prev, f.src) {
		return nil
	}
	nodes := []*sitter.Node{n}
	for continuesFunction(n, f.src) {
		n = erlangSibling(n.NextNamedSibling(), true)
		if n == nil || n.Kind() != "fun_decl" {
			break
		}
		nodes = append(nodes, n)
	}
	return nodes
}

func continuesFunction(n *sitter.Node, src []byte) bool {
	return n != nil && n.Kind() == "fun_decl" && n.EndByte() > n.StartByte() && src[n.EndByte()-1] == ';'
}

func erlangSibling(n *sitter.Node, forward bool) *sitter.Node {
	for n != nil && n.IsExtra() {
		if forward {
			n = n.NextNamedSibling()
		} else {
			n = n.PrevNamedSibling()
		}
	}
	return n
}

func erlangReference(m *match, e *Edge) {
	if m.reference == "import" {
		return
	}
	e.DstName, e.Recv = unquoteImport(e.DstName), unquoteImport(e.Recv)
	if m.reference != "call" {
		return
	}
	for p := m.node.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "clause_body", "guard", "pp_define":
			return
		}
	}
	// In specifications, count() is a type use, not a call to count/0.
	e.Kind = "references"
}
