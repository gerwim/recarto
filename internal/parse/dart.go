package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Dart keeps a signature and function body as consecutive siblings. Cover
// both in the hash and span so references in the body belong to the method.
func dartDefinition(n *sitter.Node, s *Symbol) []*sitter.Node {
	if p := n.Parent(); p != nil && (p.Kind() == "method_signature" || p.Kind() == "declaration") {
		n = p
		if s.Kind == "function" {
			s.Kind = "method"
		}
	}
	nodes := withAttributes(n, "annotation")
	for next := n.NextNamedSibling(); next != nil; next = next.NextNamedSibling() {
		if next.Kind() == "function_body" {
			nodes = append(nodes, next)
		}
		if !next.IsExtra() {
			break
		}
	}
	return nodes
}

// Dart expressions are sibling sequences. For x?.read(data), a selector
// holding the arguments follows a selector holding ?.read. A property read
// without the arguments must not become a call.
func (f *extraction) dartReference(m *match, e *Edge) {
	switch m.node.Kind() {
	case "cascade_section":
		if p := m.node.Parent(); p != nil {
			if base := p.NamedChild(0); base != nil && (base.Kind() == "identifier" || base.Kind() == "this") {
				e.Recv = f.text(base)
			}
		}
	case "selector":
		prev := m.node.PrevNamedSibling()
		if prev == nil {
			return
		}
		switch prev.Kind() {
		case "identifier":
			e.DstName = f.text(prev)
			if startsUpper(e.DstName) {
				e.Syntax = "new"
			}
		case "selector":
			part := prev.NamedChild(0)
			if part == nil || (part.Kind() != "unconditional_assignable_selector" && part.Kind() != "conditional_assignable_selector") {
				return
			}
			e.DstName = f.text(part.NamedChild(0))
			base := prev.PrevNamedSibling()
			if base == nil {
				return
			}
			start := base
			for start.Kind() == "selector" && start.PrevNamedSibling() != nil {
				start = start.PrevNamedSibling()
			}
			e.Recv = strings.TrimSuffix(string(f.src[start.StartByte():base.EndByte()]), "!")
			e.Recv = strings.TrimPrefix(e.Recv, "this.")
		}
		e.StartByte, e.Line = prev.StartByte(), prev.StartPosition().Row+1
	}
}
