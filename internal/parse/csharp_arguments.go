package parse

import (
	"bytes"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// An incomplete list (including a conditional compilation branch) gives no
// safe bound. Preserve candidates while an editor is in the middle of a call.
func (f *extraction) csharpArguments(n *sitter.Node) int {
	list := n.ChildByFieldName("arguments")
	if list == nil {
		switch n.Kind() {
		case "implicit_object_creation_expression":
			list = namedChildOfKind(n, "argument_list")
		case "object_creation_expression":
			// new Box { Value = 1 } omits the empty argument list.
			if n.ChildByFieldName("initializer") != nil {
				return 0
			}
			count, _ := genericCreationArgs(n.Parent())
			return count
		}
	}
	if list == nil || list.HasError() {
		return -1
	}
	count := 0
	for i, k := uint(0), list.NamedChildCount(); i < k; i++ {
		child := list.NamedChild(i)
		if child.IsExtra() {
			continue
		}
		if child.Kind() != "argument" {
			return -1
		}
		// In Set(new Map<K, V> { ... }), the grammar can split at the
		// type argument comma. Count the continuation only once.
		if i+1 < k && f.splitCreation(child) {
			continue
		}
		count++
	}
	return count
}

func (f *extraction) splitCreation(arg *sitter.Node) bool {
	part := f.src[arg.StartByte():arg.EndByte()]
	if bytes.IndexByte(part, '<') < 0 || !bytes.Contains(part, []byte("new")) {
		return false
	}
	open := namedChildOfKind(arg, "binary_expression")
	if branch := namedChildOfKind(arg, "conditional_expression"); branch != nil {
		open = branch.ChildByFieldName("alternative")
	}
	_, split := genericCreationArgs(open)
	return split
}

// Tree-sitter can read the brackets in new List<(K, V)>(size) or a
// new Map<K, V> initializer as comparisons. Only recover when the inner
// new has neither arguments nor an initializer of its own. A genuine
// comparison such as new Amount() < low can never meet that condition.
func genericCreationArgs(open *sitter.Node) (count int, split bool) {
	if open == nil || open.Kind() != "binary_expression" || !hasChild(open, "<") {
		return -1, false
	}
	obj := open.ChildByFieldName("left")
	if obj == nil || obj.Kind() != "object_creation_expression" || obj.ChildByFieldName("arguments") != nil || obj.ChildByFieldName("initializer") != nil {
		return -1, false
	}
	end := open.Parent()
	if end != nil && end.Kind() == "conditional_expression" && end.EndByte() == open.EndByte() {
		end = end.Parent()
	}
	if end != nil && end.Kind() == "argument" {
		arg := end.NextNamedSibling()
		if arg == nil || arg.Kind() != "argument" {
			return -1, false
		}
		end = namedChildOfKind(arg, "binary_expression")
		split = true
	}
	if end == nil || end.Kind() != "binary_expression" || !hasChild(end, ">") {
		return -1, false
	}
	right := end.ChildByFieldName("right")
	if right != nil && !right.HasError() {
		switch right.Kind() {
		case "initializer_expression":
			return 0, split
		case "parenthesized_expression":
			return 1, split
		}
	}
	return -1, false
}

func (f *extraction) csharpParameters(n *sitter.Node) *ParameterList {
	var list *sitter.Node
	switch n.Kind() {
	case "class_declaration", "record_declaration", "struct_declaration":
		// Primary constructors have no parameters field in the grammar.
		list = namedChildOfKind(n, "parameter_list")
	case "method_declaration", "constructor_declaration", "local_function_statement":
		list = n.ChildByFieldName("parameters")
	}
	if list == nil || list.HasError() {
		return nil
	}
	var p ParameterList
	ordinary := n.Kind() == "method_declaration" && n.ChildByFieldName("type_parameters") == nil
	for i, k := uint(0), list.ChildCount(); i < k; i++ {
		child := list.Child(i)
		switch child.Kind() {
		case "parameter":
			if child.ChildByFieldName("type") == nil {
				return nil
			}
			param := f.csharpParameter(child)
			if !f.optionalParameter(child) {
				p.Required++
				if ordinary && !hasChild(child, "modifier") {
					param.Overload = f.csharpOverloadType(child.ChildByFieldName("type"), 0)
				}
			}
			p.Items = append(p.Items, param)
		case "params":
			// The grammar flattens the final parameter into the list.
			p.Items = append(p.Items, f.csharpParameter(list))
			p.Variadic = true
			return &p
		default:
			if child.IsNamed() && !child.IsExtra() {
				return nil
			}
		}
	}
	return &p
}

func (f *extraction) csharpParameter(node *sitter.Node) Parameter {
	p := Parameter{Name: strings.TrimPrefix(f.text(node.ChildByFieldName("name")), "@")}
	typ := node.ChildByFieldName("type")
	for typ != nil && len(p.Types) <= maxElementDepth {
		for typ != nil && typ.Kind() == "nullable_type" {
			typ = typ.ChildByFieldName("type")
		}
		if typ == nil {
			break
		}
		var ref TypeName
		switch typ.Kind() {
		case "array_type":
			// A target-typed creation can be an element of an array.
		case "identifier", "generic_name", "qualified_name", "alias_qualified_name":
			ref.Name, ref.Rooted = f.csharpType(typ)
		default:
			return p
		}
		p.Types = append(p.Types, ref)
		typ = f.csharpElement(typ)
	}
	return p
}

// Type-level construction is a fallback after all explicit constructors
// have been tried. A non-partial class with an instance constructor has no
// implicit default. A struct still permits default construction. A partial
// declaration can have constructors in another file or generated source.
func (f *extraction) csharpImplicitConstructor(n *sitter.Node, s *Symbol) {
	if s.Kind == "struct" || s.Kind == "record" && hasChild(n, "struct") {
		// A single interval cannot represent both zero and a required
		// multi-argument primary constructor. Keep the type as a candidate.
		s.Parameters = nil
		return
	}
	if s.Parameters != nil || hasModifier(n, "partial", f.src) || n.HasError() {
		return
	}
	body := n.ChildByFieldName("body")
	if body != nil {
		for i, k := uint(0), body.NamedChildCount(); i < k; i++ {
			decl := body.NamedChild(i)
			if decl.Kind() == "constructor_declaration" && !hasModifier(decl, "static", f.src) {
				s.Dispatch = "explicit_ctor"
				return
			}
		}
	}
	s.Parameters = &ParameterList{}
}

func (f *extraction) optionalParameter(param *sitter.Node) bool {
	for i, k := uint(0), param.ChildCount(); i < k; i++ {
		child := param.Child(i)
		switch child.Kind() {
		case "=":
			return true
		case "attribute_list":
			for j, end := uint(0), child.NamedChildCount(); j < end; j++ {
				attr := child.NamedChild(j)
				if attr.Kind() != "attribute" {
					continue
				}
				name, _ := f.csharpType(attr.ChildByFieldName("name"))
				switch name[strings.LastIndexByte(name, '.')+1:] {
				case "Optional", "OptionalAttribute":
					return true
				}
			}
		}
	}
	return false
}
