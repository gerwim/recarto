package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// hclDefinition gives a block the address used to reference it in Terraform.
// For instance, resource "aws_s3_bucket" "logs" is aws_s3_bucket.logs,
// while a data source retains its data. prefix.
func (f *extraction) hclDefinition(m *match, s *Symbol) {
	switch s.Kind {
	case "local":
		s.RecvType = "local"
	case "block":
		kind, label := f.text(m.typ), f.text(m.owner)
		switch kind {
		case "resource":
			s.Kind, s.RecvType = kind, label
		case "data", "ephemeral":
			s.Kind, s.RecvType = kind, kind+"."+label
		case "variable":
			s.Kind, s.RecvType = kind, "var"
		case "module", "output", "provider", "check":
			s.Kind, s.RecvType = kind, kind
		default:
			// HCL is also used outside Terraform. Keep arbitrary block
			// keywords out of the graph's symbol-kind vocabulary.
			s.RecvType = kind
			if label != "" {
				s.RecvType += "." + label
			}
		}
	}
}

// hclAddress stops before indexing, splats, or access to a resource's own
// fields. Those select values within the same resource, not new symbols.
func (f *extraction) hclAddress(expr *sitter.Node, root string) string {
	parts := 1
	switch root {
	case "count", "each", "path", "terraform", "self":
		return ""
	case "data", "ephemeral":
		parts = 2
	}
	for range parts {
		expr = expr.NextNamedSibling()
		if expr == nil || expr.Kind() != "get_attr" {
			return ""
		}
		name := f.text(expr.NamedChild(0))
		if name == "" {
			return ""
		}
		root += "." + name
	}
	return root
}
