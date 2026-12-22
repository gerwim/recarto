package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

const maxElementDepth = 16

// Walk only constructs that pass their target type to a child expression.
// An argument, arbitrary binary expression or inner lambda must never borrow
// the enclosing method's result. Each recursive step crosses a collection
// boundary and is bounded even in malformed or machine-generated input.
func (f *extraction) csharpTarget(n *sitter.Node, depth int, use *ArgumentUse) *sitter.Node {
	if depth > maxElementDepth {
		return nil
	}
	for n != nil {
		parent := n.Parent()
		if parent == nil {
			return nil
		}
		switch parent.Kind() {
		case "parenthesized_expression":
		case "conditional_expression":
			if test := parent.ChildByFieldName("condition"); test == nil || test.StartByte() == n.StartByte() {
				return nil
			}
		case "switch_expression_arm":
			parent = parent.Parent()
			if parent == nil || parent.Kind() != "switch_expression" {
				return nil
			}
		case "return_statement", "arrow_expression_clause", "yield_statement":
			return f.csharpReturn(parent)
		case "variable_declarator":
			if decl := parent.Parent(); decl != nil && decl.Kind() == "variable_declaration" {
				return decl.ChildByFieldName("type")
			}
			return nil
		case "property_declaration", "cast_expression", "array_creation_expression", "object_creation_expression":
			return parent.ChildByFieldName("type")
		case "implicit_object_creation_expression":
			// A collection initializer belonging to a target-typed new().
			if n.Kind() != "initializer_expression" {
				return nil
			}
		case "argument":
			f.csharpArgumentUse(parent, depth, use)
			return nil
		case "expression_element", "initializer_expression", "assignment_expression":
			return f.csharpCollectionTarget(n, parent, depth, use)
		default:
			return nil
		}
		n = parent
	}
	return nil
}

// A resolved parent call will supply the parameter types. Keep enough
// information to select the right parameter after overload resolution.
func (f *extraction) csharpArgumentUse(arg *sitter.Node, depth int, use *ArgumentUse) {
	list := arg.Parent()
	if list == nil || list.Kind() != "argument_list" || list.HasError() {
		return
	}
	if call := list.Parent(); call != nil {
		use.ParentEnd = call.EndByte()
		use.Position = childPosition(list, arg)
		use.Name = strings.TrimPrefix(f.text(arg.ChildByFieldName("name")), "@")
		use.Elements = depth
	}
}

func (f *extraction) csharpCollectionTarget(n, parent *sitter.Node, depth int, use *ArgumentUse) *sitter.Node {
	switch parent.Kind() {
	case "expression_element":
		item := parent.Parent()
		if item == nil || item.Kind() != "collection_element" {
			return nil
		}
		list := item.Parent()
		if list == nil || list.Kind() != "collection_expression" {
			return nil
		}
		return f.csharpElement(f.csharpTarget(list, depth+1, use))
	case "initializer_expression":
		if outer := parent.Parent(); outer != nil && outer.Kind() == "initializer_expression" {
			// Dictionary collection initializer { { key, value } }.
			index := childPosition(parent, n)
			return f.csharpMapArgument(f.csharpTarget(outer, depth+1, use), index)
		}
		return f.csharpElement(f.csharpTarget(parent, depth+1, use))
	case "assignment_expression":
		// In a dictionary initializer, [key] = new() has the value type.
		left := parent.ChildByFieldName("left")
		list := parent.Parent()
		if left != nil && left.Kind() == "element_binding_expression" && list != nil && list.Kind() == "initializer_expression" {
			return f.csharpMapArgument(f.csharpTarget(list, depth+1, use), 1)
		}
	}
	return nil
}

func (f *extraction) csharpReturn(statement *sitter.Node) *sitter.Node {
	for n := statement.Parent(); n != nil; n = n.Parent() {
		var typ *sitter.Node
		switch n.Kind() {
		case "method_declaration":
			typ = n.ChildByFieldName("returns")
		case "local_function_statement", "property_declaration", "indexer_declaration", "operator_declaration", "conversion_operator_declaration":
			typ = n.ChildByFieldName("type")
		case "lambda_expression", "anonymous_method_expression", "constructor_declaration", "destructor_declaration":
			return nil
		default:
			continue
		}
		if statement.Kind() == "yield_statement" {
			return f.csharpElement(typ)
		}
		if hasModifier(n, "async", f.src) {
			return f.csharpAwaited(typ)
		}
		return typ
	}
	return nil
}

// Recognize common BCL sequences. An arbitrary custom Container<T> can
// accept something entirely different in its Add method.
func (f *extraction) csharpElement(typ *sitter.Node) *sitter.Node {
	if typ == nil {
		return nil
	}
	if typ.Kind() == "array_type" {
		return typ.ChildByFieldName("type")
	}
	name, args := f.csharpGeneric(typ)
	switch name {
	case "IEnumerable", "IEnumerator", "IAsyncEnumerable", "IAsyncEnumerator",
		"IList", "ICollection", "IReadOnlyList", "IReadOnlyCollection", "ISet", "IReadOnlySet",
		"List", "HashSet", "SortedSet", "Collection", "ReadOnlyCollection", "ObservableCollection",
		"ImmutableArray", "ImmutableList", "IImmutableList", "ImmutableHashSet", "Span", "ReadOnlySpan":
		return typeArgument(args, 0, 1)
	}
	return nil
}

func (f *extraction) csharpMapArgument(typ *sitter.Node, index int) *sitter.Node {
	name, args := f.csharpGeneric(typ)
	switch name {
	case "Dictionary", "SortedDictionary", "SortedList", "ConcurrentDictionary", "IDictionary":
		return typeArgument(args, index, 2)
	}
	return nil
}

func (f *extraction) csharpGeneric(typ *sitter.Node) (string, *sitter.Node) {
	for typ != nil {
		switch typ.Kind() {
		case "nullable_type":
			typ = typ.ChildByFieldName("type")
		case "qualified_name", "alias_qualified_name":
			typ = typ.ChildByFieldName("name")
		case "generic_name":
			return f.text(typ.NamedChild(0)), namedChildOfKind(typ, "type_argument_list")
		default:
			return "", nil
		}
	}
	return "", nil
}

func typeArgument(list *sitter.Node, index, count int) *sitter.Node {
	if list == nil || list.HasError() {
		return nil
	}
	var result *sitter.Node
	n := 0
	for i, k := uint(0), list.NamedChildCount(); i < k; i++ {
		c := list.NamedChild(i)
		if !c.IsExtra() {
			if n == index {
				result = c
			}
			n++
		}
	}
	if n != count {
		return nil
	}
	return result
}

func childPosition(parent, part *sitter.Node) int {
	pos := 0
	for i, k := uint(0), parent.NamedChildCount(); i < k; i++ {
		n := parent.NamedChild(i)
		if n.StartByte() == part.StartByte() {
			return pos
		}
		if !n.IsExtra() {
			pos++
		}
	}
	return -1
}
