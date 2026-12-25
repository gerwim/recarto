package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// A single local embedded type can supply a promoted method. Named
// fields also participate in selector lookup and can hide that method.
// The dispatch key is "embed,<type>,<field>,..." with whole identifiers
// delimited by commas. Go identifiers cannot contain a comma.
func goEmbedding(n *sitter.Node, src []byte) string {
	if n.Kind() != "type_spec" || n.HasError() {
		return ""
	}
	body := n.ChildByFieldName("type")
	if body == nil {
		return ""
	}
	switch body.Kind() {
	case "struct_type":
		body = namedChildOfKind(body, "field_declaration_list")
		if body == nil {
			return ""
		}
	case "interface_type":
	default:
		return ""
	}
	var target string
	for i, count := uint(0), body.NamedChildCount(); i < count; i++ {
		field := body.NamedChild(i)
		var typ *sitter.Node
		switch field.Kind() {
		case "type_elem":
			if field.NamedChildCount() != 1 {
				return ""
			}
			typ = field.NamedChild(0)
		case "field_declaration":
			if field.ChildByFieldName("name") != nil {
				continue
			}
			typ = field.ChildByFieldName("type")
		default:
			continue
		}
		if target != "" || typ == nil || typ.Kind() != "type_identifier" {
			return ""
		}
		target = typ.Utf8Text(src)
	}
	if target == "" {
		return ""
	}
	var dispatch strings.Builder
	dispatch.WriteString("embed,")
	dispatch.WriteString(target)
	dispatch.WriteByte(',')
	for i, count := uint(0), body.NamedChildCount(); i < count; i++ {
		field := body.NamedChild(i)
		if field.Kind() != "field_declaration" {
			continue
		}
		for j, num := uint(0), field.ChildCount(); j < num; j++ {
			if field.FieldNameForChild(uint32(j)) == "name" {
				dispatch.WriteString(field.Child(j).Utf8Text(src))
				dispatch.WriteByte(',')
			}
		}
	}
	return dispatch.String()
}
