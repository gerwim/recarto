package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func sqlName(raw string) string {
	name := unquoteImport(raw)
	if raw != name && len(raw) >= 2 {
		quote := raw[:1]
		return strings.ReplaceAll(name, quote+quote, quote)
	}
	if len(raw) >= 2 && raw[0] == '[' && raw[len(raw)-1] == ']' {
		return strings.ReplaceAll(raw[1:len(raw)-1], "]]", "]")
	}
	return raw
}

func (f *extraction) sqlSchema(n *sitter.Node) string {
	if obj := n.Parent(); obj != nil && obj.Kind() == "object_reference" {
		return sqlName(f.text(obj.ChildByFieldName("schema")))
	}
	return ""
}

func (f *extraction) sqlReference(m *match, e *Edge) {
	e.DstName = sqlName(e.DstName)
	if schema := f.sqlSchema(m.name); schema != "" {
		if m.reference == "call" {
			e.Recv = schema
		} else {
			e.DstName = schema + "." + e.DstName
		}
	}
}
