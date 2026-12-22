package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// Only a positional record creates a property for each parameter.
// A primary constructor on an ordinary class does not.
func csharpRecordProperty(name *sitter.Node) bool {
	p := name.Parent()
	if p == nil || p.Kind() != "parameter" {
		return false
	}
	list := p.Parent()
	if list == nil || list.Kind() != "parameter_list" {
		return false
	}
	owner := list.Parent()
	return owner != nil && owner.Kind() == "record_declaration"
}

// In x.Property.Run(), capture the first hop for type lookup. Invocations,
// indexers and longer paths need separate evidence for their result.
func (f *extraction) csharpMemberAccess(n *sitter.Node) *MemberAccess {
	var recv, name *sitter.Node
	switch n.Kind() {
	case "member_access_expression":
		recv = n.ChildByFieldName("expression")
		name = n.ChildByFieldName("name")
	case "conditional_access_expression":
		recv = n.ChildByFieldName("condition")
		if member := namedChildOfKind(n, "member_binding_expression"); member != nil {
			name = member.ChildByFieldName("name")
		}
	}
	if name == nil || name.Kind() != "identifier" {
		return nil
	}
	recv = unwrapCSharpExpression(recv)
	if recv == nil {
		return nil
	}
	switch recv.Kind() {
	case "member_access_expression":
		owner := recv.ChildByFieldName("expression")
		if owner == nil || owner.Kind() != "this" {
			return nil
		}
		field := recv.ChildByFieldName("name")
		if field == nil || field.Kind() != "identifier" {
			return nil
		}
		return &MemberAccess{Receiver: "this." + f.text(field), Name: f.text(name)}
	case "identifier":
		return &MemberAccess{Receiver: f.text(recv), Name: f.text(name)}
	}
	return nil
}

// Follow an initializer only through transparent expression wrappers.
// A var in a foreach loop or a deconstruction has different semantics.
func (f *extraction) csharpInferredType(name *sitter.Node) *sitter.Node {
	decl := name.Parent()
	if decl == nil || decl.Kind() != "variable_declarator" {
		return nil
	}
	n := name.NextNamedSibling()
	for n != nil && n.IsExtra() {
		n = n.NextNamedSibling()
	}
	n = unwrapCSharpExpression(n)
	if n == nil {
		return nil
	}
	switch n.Kind() {
	case "invocation_expression", "await_expression":
		if n.Kind() == "invocation_expression" {
			if known := f.csharpServiceResult(n); known != nil {
				return known
			}
		}
		if scope := localScope("csharp", name); scope != nil {
			f.csharpResultUse(n, f.text(name), decl.EndByte(), f.scopeEnd(scope))
		}
		return nil
	case "object_creation_expression", "cast_expression":
		return n.ChildByFieldName("type")
	case "as_expression":
		return n.ChildByFieldName("right")
	}
	return nil
}

// Parentheses and null suppression preserve the underlying type. Other
// postfix operators (such as ++ on an overloaded type) may change it.
func unwrapCSharpExpression(n *sitter.Node) *sitter.Node {
	for n != nil {
		switch n.Kind() {
		case "parenthesized_expression":
		case "postfix_unary_expression":
			if !hasChild(n, "!") {
				return n
			}
		default:
			return n
		}
		n = n.NamedChild(0)
		for n != nil && n.IsExtra() {
			n = n.NextNamedSibling()
		}
	}
	return nil
}
