package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func (f *extraction) powershellDefinition(n *sitter.Node, s *Symbol) {
	switch s.Kind {
	case "property":
		s.Name = strings.TrimPrefix(s.Name, "$")
		s.NameByte++
	case "method":
		if p := n.Parent(); p != nil && strings.EqualFold(f.text(p.NamedChild(0)), s.Name) {
			s.Kind = "constructor"
		}
	}
}

func (f *extraction) powershellReference(m *match, e *Edge) {
	if m.node.Kind() == "command" {
		switch strings.ToLower(e.DstName) {
		case "using", "import-module":
			e.Kind, e.DstName = "imports", f.moduleArgument(m.node)
		}
		return
	}
	if strings.EqualFold(e.Recv, "$this") {
		e.Recv = "this"
	} else if m.receiver != nil && m.receiver.Kind() == "type_literal" {
		e.Recv = strings.Trim(e.Recv, "[]")
		if strings.EqualFold(e.DstName, "new") {
			e.DstName, e.Recv, e.Syntax = e.Recv, "", "new"
		}
	}
}

func (f *extraction) moduleArgument(n *sitter.Node) string {
	args := n.ChildByFieldName("command_elements")
	if args == nil {
		return ""
	}
	for i, k := uint(0), args.NamedChildCount(); i < k; i++ {
		arg := args.NamedChild(i)
		switch arg.Kind() {
		case "command_argument_sep", "command_parameter":
			continue
		case "generic_token":
			name := f.text(arg)
			if strings.EqualFold(name, "module") || strings.EqualFold(name, "namespace") {
				continue
			}
			return name
		case "array_literal_expression":
			value := f.text(arg)
			if !strings.Contains(value, "$") {
				return unquoteImport(value)
			}
		}
		return ""
	}
	return ""
}
