package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func (f *extraction) elixirDefinition(n *sitter.Node, s *Symbol) {
	if s.Kind != "function" {
		if i := strings.LastIndexByte(s.Name, '.'); i >= 0 {
			s.RecvType, s.Name = s.Name[:i], s.Name[i+1:]
			s.NameByte += uint(i + 1)
		}
		return
	}
	switch f.text(n.ChildByFieldName("target")) {
	case "defmacro", "defmacrop", "defguard", "defguardp":
		s.Kind = "macro"
	default:
		if p := n.Parent(); p != nil && p.Kind() == "do_block" {
			if owner := p.Parent(); owner != nil {
				switch f.text(owner.ChildByFieldName("target")) {
				case "defprotocol", "defimpl":
					s.Kind = "method"
				}
			}
		}
	}
}

// Elixir represents declaration heads, attributes, and map field reads as
// calls. A guard expression to the right of "when" is still executable.
func (f *extraction) elixirCall(m *match) bool {
	if m.receiver != nil && m.receiver.Kind() == "identifier" && m.node.NamedChildCount() == 1 {
		return false
	}
	head := m.node
	for p := m.node.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "source", "do_block", "pair":
			return true
		case "unary_operator":
			if f.text(p.ChildByFieldName("operator")) == "@" {
				return false
			}
		case "binary_operator":
			if f.text(p.ChildByFieldName("operator")) == "when" && p.NamedChild(0).Id() == head.Id() {
				head = p
			}
		case "arguments":
			if parent := p.Parent(); parent != nil && p.NamedChild(0).Id() == head.Id() {
				switch f.text(parent.ChildByFieldName("target")) {
				case "def", "defp", "defdelegate", "defmacro", "defmacrop", "defguard", "defguardp", "defn", "defnp":
					return false
				}
			}
		}
	}
	return true
}
