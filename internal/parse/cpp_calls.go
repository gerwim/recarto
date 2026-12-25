package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Other declarations can supply default arguments. Only rule out calls
// with too many arguments. Skip nested declarators such as functions
// returning function pointers, which have multiple parameter lists.
func (f *extraction) cppParameters(decl *sitter.Node) *ParameterList {
	if decl == nil || decl.Kind() != "function_declarator" {
		return nil
	}
	name := decl.ChildByFieldName("declarator")
	if name == nil || name.HasError() {
		return nil
	}
	switch name.Kind() {
	case "identifier", "field_identifier", "qualified_identifier":
	default:
		return nil
	}
	count := f.cppArity(decl.ChildByFieldName("parameters"), true)
	if count < 0 {
		return nil
	}
	return &ParameterList{countOnly: count}
}

// Count direct children so commas inside expressions, templates and
// lambdas do not add arguments. A C-style ellipsis is an unnamed token.
func (f *extraction) cppArity(list *sitter.Node, params bool) int {
	if list == nil || list.HasError() {
		return -1
	}
	count := 0
	for i, k := uint(0), list.ChildCount(); i < k; i++ {
		n := list.Child(i)
		if n.IsExtra() {
			continue
		}
		kind := n.Kind()
		switch kind {
		case "(", ")", ",":
			continue
		case "...", "variadic_parameter_declaration", "parameter_pack_expansion":
			return -1
		}
		if strings.HasPrefix(kind, "preproc_") {
			return -1
		}
		if params {
			if kind != "parameter_declaration" && kind != "optional_parameter_declaration" {
				return -1
			}
			if n.ChildByFieldName("declarator") == nil {
				if f.text(n) == "void" {
					continue
				}
				// A bare identifier may expand to several parameters.
				if typ := n.ChildByFieldName("type"); typ == nil || typ.Kind() == "type_identifier" {
					return -1
				}
			}
		}
		count++
	}
	return count
}
