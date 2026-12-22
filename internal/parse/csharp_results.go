package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// Keep the result as written at the declaration. An asynchronous call
// exposes the task until an await unwraps it.
func (f *extraction) csharpResults(n *sitter.Node, s *Symbol) {
	var typ *sitter.Node
	switch n.Kind() {
	case "method_declaration":
		typ = n.ChildByFieldName("returns")
	case "local_function_statement":
		typ = n.ChildByFieldName("type")
	default:
		return
	}
	s.ResultType = f.csharpResultName(typ)
	s.AwaitedType = f.csharpResultName(f.csharpAwaited(typ))
}

func (f *extraction) csharpAwaited(typ *sitter.Node) *sitter.Node {
	name, args := f.csharpGeneric(typ)
	if name == "Task" || name == "ValueTask" {
		return typeArgument(args, 0, 1)
	}
	return nil
}

// An open type parameter cannot be interpreted as a concrete type with
// the same name elsewhere. Generic substitution needs the caller's types.
func (f *extraction) csharpResultName(typ *sitter.Node) TypeName {
	for typ != nil && typ.Kind() == "nullable_type" {
		typ = typ.ChildByFieldName("type")
	}
	if typ == nil || typ.HasError() {
		return TypeName{}
	}
	switch typ.Kind() {
	case "identifier":
		name := f.text(typ)
		if name == "dynamic" || name == "var" || f.csharpTypeParameter(typ, name) {
			return TypeName{}
		}
	case "generic_name", "qualified_name", "alias_qualified_name", "predefined_type":
	default:
		return TypeName{}
	}
	name, rooted := f.csharpType(typ)
	if name == "void" {
		return TypeName{}
	}
	return TypeName{Name: name, Rooted: rooted}
}

func (f *extraction) csharpTypeParameter(n *sitter.Node, name string) bool {
	for n = n.Parent(); n != nil; n = n.Parent() {
		switch n.Kind() {
		case "method_declaration", "local_function_statement", "class_declaration", "interface_declaration", "record_declaration", "struct_declaration":
			list := namedChildOfKind(n, "type_parameter_list")
			if list == nil {
				continue
			}
			for i, k := uint(0), list.NamedChildCount(); i < k; i++ {
				if f.text(list.NamedChild(i).ChildByFieldName("name")) == name {
					return true
				}
			}
		}
	}
	return false
}

// A return value may be consumed directly or stored in an inferred local.
// Record only the dependency: resolution must establish which declaration
// actually produced it. Unwrap ConfigureAwait only in an await expression.
func (f *extraction) csharpResultUse(expr *sitter.Node, name string, start, end uint) {
	if expr == nil || name == "" || end <= start || end > uint(len(f.src)) {
		return
	}
	awaited := expr.Kind() == "await_expression"
	if awaited {
		expr = unwrapCSharpExpression(expr.NamedChild(0))
	}
	if expr == nil || expr.Kind() != "invocation_expression" || expr.HasError() {
		return
	}
	if awaited {
		fn := expr.ChildByFieldName("function")
		if fn != nil && fn.Kind() == "member_access_expression" && f.text(fn.ChildByFieldName("name")) == "ConfigureAwait" && f.csharpArguments(expr) == 1 {
			expr = unwrapCSharpExpression(fn.ChildByFieldName("expression"))
			if expr == nil || expr.Kind() != "invocation_expression" {
				return
			}
		}
	}
	if expr.EndByte() > start {
		return
	}
	f.Results = append(f.Results, ResultUse{ProducerEnd: expr.EndByte(), Name: name, StartByte: start, ScopeEnd: end, Awaited: awaited})
}
