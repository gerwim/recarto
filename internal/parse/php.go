package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func phpName(name string) string {
	return strings.ReplaceAll(strings.TrimPrefix(name, "\\"), "\\", ".")
}

func (f *extraction) phpType(n *sitter.Node) string {
	for n != nil {
		switch n.Kind() {
		case "optional_type", "named_type":
			n = n.NamedChild(0)
		case "qualified_name", "name":
			return phpName(f.text(n))
		default:
			return ""
		}
	}
	return ""
}

func phpReceiver(recv string) string {
	switch recv {
	case "$this", "self", "static":
		return "this"
	}
	if member, ok := strings.CutPrefix(recv, "$this->"); ok {
		return "this." + member
	}
	return phpName(recv)
}
