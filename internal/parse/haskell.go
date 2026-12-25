package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

func haskellDefinition(n *sitter.Node, s *Symbol) {
	s.FileScoped = s.Kind == "module"
	if p := n.Parent(); p != nil && s.Kind == "function" && p.Kind() == "instance_declarations" {
		s.Kind = "method"
	}
}
