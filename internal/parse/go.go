package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// goType returns the declaring type used in method qualified names.
// A package qualifier or type arguments are not part of Box.Get.
func goType(n *sitter.Node, src []byte) string {
	for n != nil {
		switch n.Kind() {
		case "type_identifier":
			return n.Utf8Text(src)
		case "pointer_type", "parenthesized_type":
			n = n.NamedChild(0)
		case "generic_type":
			n = n.ChildByFieldName("type")
		case "qualified_type":
			n = n.ChildByFieldName("name")
		default:
			return ""
		}
	}
	return ""
}

// goValues pairs a, b := A{}, &B{} (and the var spelling) in source
// order. Skip blanks but count their position. Calls returning multiple
// results have no independently inferable type for each left-hand side.
func goValues(decl *sitter.Node, src []byte) []TypeBinding {
	left, right := decl.ChildByFieldName("left"), decl.ChildByFieldName("right")
	if decl.Kind() == "var_spec" {
		left, right = decl, decl.ChildByFieldName("value")
	}
	if left == nil || right == nil || left.HasError() || right.HasError() {
		return nil
	}
	var out []TypeBinding
	var scope *sitter.Node
	j, values := uint(0), right.NamedChildCount()
	for i, n := uint(0), left.NamedChildCount(); i < n; i++ {
		name := left.NamedChild(i)
		if name.Kind() != "identifier" {
			continue
		}
		for j < values && right.NamedChild(j).IsExtra() {
			j++
		}
		value := right.NamedChild(j)
		if value == nil {
			return nil
		}
		j++
		ident := name.Utf8Text(src)
		if ident == "" || ident == "_" {
			continue
		}
		if typ := goValueType(value, src); typ != "" {
			if len(out) == 0 {
				scope = goLocalScope(decl)
			}
			b := TypeBinding{Name: ident, TypeName: typ, StartByte: name.StartByte()}
			localBinding(&b, decl, scope)
			out = append(out, b)
		}
	}
	// Recovery can drop a missing left-hand identifier and shift every
	// pair. Never infer a type from mismatched expression lists.
	for ; j < values; j++ {
		if !right.NamedChild(j).IsExtra() {
			return nil
		}
	}
	return out
}

func goValueType(value *sitter.Node, src []byte) string {
	for value != nil {
		switch value.Kind() {
		case "unary_expression":
			value = value.ChildByFieldName("operand")
		case "parenthesized_expression":
			value = value.NamedChild(0)
		case "composite_literal":
			return goType(value.ChildByFieldName("type"), src)
		case "call_expression":
			fn, args := value.ChildByFieldName("function"), value.ChildByFieldName("arguments")
			if fn != nil && fn.Utf8Text(src) == "new" && args != nil {
				return goType(args.NamedChild(0), src)
			}
			return ""
		default:
			return ""
		}
	}
	return ""
}

// Go's type_spec starts after the type keyword. Include that keyword in
// snippets for a single spec, but keep separate spans for grouped types.
func goDeclaration(n *sitter.Node) *sitter.Node {
	if p := n.Parent(); p != nil && p.Kind() == "type_declaration" && singleDeclaration(p) {
		return p
	}
	return n
}

// Initializers of if/for/switch and each switch/select clause have their
// own implicit block. A package-level var has no enclosing local scope.
func goLocalScope(decl *sitter.Node) *sitter.Node {
	for p := decl.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "block", "if_statement", "for_statement", "expression_switch_statement",
			"type_switch_statement", "type_case", "expression_case", "default_case", "communication_case":
			return p
		}
	}
	return nil
}
