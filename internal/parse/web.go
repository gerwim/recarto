package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// Keep export/default, decorators, and the declaration keyword in snippets.
// Each declarator of a shared declaration must keep its own distinct span.
func webDeclaration(n *sitter.Node, s *Symbol) []*sitter.Node {
	if s.Kind == "binding" && webCallback(n.ChildByFieldName("value")) == nil {
		return nil
	}
	if s.Kind == "method" {
		if hasChild(n, "static") {
			s.Dispatch = "static"
		}
		return withAttributes(n, "decorator")
	}
	if n.Kind() == "variable_declarator" {
		if p := n.Parent(); p != nil && (p.Kind() == "lexical_declaration" || p.Kind() == "variable_declaration") &&
			singleDeclaration(p) {
			n = p
		}
	}
	if p := n.Parent(); p != nil && p.Kind() == "export_statement" {
		n = p
	}
	return []*sitter.Node{n}
}

// A sole generator function or a callback passed to a curried factory
// has its own navigable implementation. Keep the variable as a binding.
// We cannot conclude that the factory returns a callable. Avoid ordinary
// data transformations such as items.map(x => convert(x)).
func webCallback(call *sitter.Node) *sitter.Node {
	if call == nil || call.Kind() != "call_expression" {
		return nil
	}
	args := call.ChildByFieldName("arguments")
	if args == nil || args.NamedChildCount() != 1 {
		return nil
	}
	fn := args.NamedChild(0)
	switch fn.Kind() {
	case "generator_function":
		return fn
	case "function_expression", "arrow_function":
		callee := call.ChildByFieldName("function")
		body := fn.ChildByFieldName("body")
		if callee != nil && callee.Kind() == "call_expression" && body != nil && body.Kind() == "statement_block" {
			return fn
		}
	}
	return nil
}

// The query already emits a literal require as an import. Dynamic require
// and obj.require still behave as ordinary calls.
func isRequireImport(m *match, e *Edge) bool {
	if m.reference != "call" || e.Recv != "" || e.DstName != "require" {
		return false
	}
	args := m.node.ChildByFieldName("arguments")
	return args != nil && args.NamedChildCount() > 0 && args.NamedChild(0).Kind() == "string"
}

func webType(n *sitter.Node, src []byte) string {
	for n != nil {
		switch n.Kind() {
		case "type_annotation", "parenthesized_type":
			n = n.NamedChild(0)
		case "generic_type", "nested_type_identifier":
			n = n.ChildByFieldName("name")
		case "union_type":
			// A nullable annotation still identifies one receiver. Two
			// concrete types give no evidence for choosing either one.
			left, right := n.NamedChild(0), n.NamedChild(1)
			switch {
			case webNullish(left, src):
				n = right
			case webNullish(right, src):
				n = left
			default:
				return ""
			}
		case "type_identifier", "identifier", "property_identifier":
			return n.Utf8Text(src)
		default:
			return ""
		}
	}
	return ""
}

func webNullish(n *sitter.Node, src []byte) bool {
	if n == nil || n.Kind() != "literal_type" {
		return false
	}
	text := n.Utf8Text(src)
	return text == "null" || text == "undefined"
}

// A component may contain both module and instance scripts. Parse them
// separately so syntax recovery cannot cross intervening template markup.
type webScript struct {
	lang string
	span sitter.Range
}

func (f *extraction) scriptLanguage(body *sitter.Node) string {
	tag := body.Parent().NamedChild(0)
	if tag == nil || tag.Kind() != "start_tag" || body.StartByte() == body.EndByte() {
		return ""
	}
	lang := "javascript"
	for i, count := uint(0), tag.NamedChildCount(); i < count; i++ {
		attr := tag.NamedChild(i)
		if attr.Kind() != "attribute" {
			continue
		}
		key := f.text(attr.NamedChild(0))
		if key != "lang" && key != "type" {
			continue
		}
		switch unquoteImport(f.text(attr.NamedChild(1))) {
		case "module", "js", "jsx", "javascript", "text/javascript", "application/javascript":
		case "ts", "typescript", "text/typescript":
			lang = "typescript"
		case "tsx":
			lang = "tsx"
		default:
			return "" // e.g. JSON data or a different preprocessor
		}
	}
	return lang
}

// TypeScript's parameter properties also define class members. A single
// parameter may have both a visibility modifier and readonly.
func parameterProperty(name *sitter.Node) bool {
	p := name.Parent()
	if p == nil || p.Kind() != "required_parameter" && p.Kind() != "optional_parameter" {
		return false
	}
	return hasChild(p, "accessibility_modifier") || hasChild(p, "readonly")
}

// let and const stop at the lexical block. A var belongs to the enclosing
// function even when its declaration appears in a nested statement block.
func webLocalScope(decl *sitter.Node) *sitter.Node {
	parent := decl.Parent()
	if parent == nil || parent.Kind() != "lexical_declaration" {
		return nil
	}
	for p := parent.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "statement_block", "for_statement", "for_in_statement", "switch_body", "program":
			return p
		}
	}
	return nil
}
