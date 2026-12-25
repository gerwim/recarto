package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// goType strips type arguments and pointer wrappers. Keep the
// qualifier in bindings so an imported Box can't become the local Box.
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
			pkg, name := n.ChildByFieldName("package"), n.ChildByFieldName("name")
			if pkg == nil || name == nil {
				return ""
			}
			return pkg.Utf8Text(src) + "." + name.Utf8Text(src)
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
			// A successful type assertion can also bind an ok flag.
			if i == 1 && j == 1 && right.NamedChild(0).Kind() == "type_assertion_expression" {
				continue
			}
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
		case "composite_literal", "type_assertion_expression":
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

// A parameter in an anonymous function is only in scope in that
// function. Names inside function types don't declare local values.
func goParameterScope(name *sitter.Node, b *TypeBinding) bool {
	if decl := name.Parent(); decl != nil && decl.Kind() == "parameter_declaration" {
		p := decl.Parent().Parent()
		switch p.Kind() {
		case "function_type", "method_elem":
			return false
		case "func_literal", "function_declaration", "method_declaration":
			b.StartByte, b.ScopeEnd = p.StartByte(), p.EndByte()
		}
	}
	return true
}

// In a type switch the alias has a more specific type only inside
// a case that names exactly one type.
func (f *extraction) goTypeSwitch(name *sitter.Node) {
	list := name.Parent()
	if list == nil || list.Kind() != "expression_list" {
		return
	}
	stmt := list.Parent()
	if stmt == nil || stmt.Kind() != "type_switch_statement" || f.text(name) == "_" {
		return
	}
	for i, count := uint(0), stmt.NamedChildCount(); i < count; i++ {
		c := stmt.NamedChild(i)
		if c.Kind() != "type_case" || c.HasError() {
			continue
		}
		var typ *sitter.Node
		for j, n := uint(0), c.ChildCount(); j < n; j++ {
			if c.FieldNameForChild(uint32(j)) == "type" {
				if typ != nil {
					typ = nil
					break
				}
				typ = c.Child(j)
			}
		}
		if t := goType(typ, f.src); t != "" && t != "nil" {
			f.Bindings = append(f.Bindings, TypeBinding{Name: f.text(name), TypeName: t, StartByte: c.StartByte(), ScopeEnd: c.EndByte()})
		}
	}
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
