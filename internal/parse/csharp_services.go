package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// The generic .NET service-provider extensions return T (or nullable T).
// Resolve only their single-type, fixed-arity forms. A method named
// GetService on an arbitrary object is insufficient evidence.
func (f *extraction) csharpServiceResult(call *sitter.Node) *sitter.Node {
	fn := call.ChildByFieldName("function")
	if fn == nil || fn.Kind() != "member_access_expression" {
		return nil
	}
	name, args := f.csharpGeneric(fn.ChildByFieldName("name"))
	count := 0
	switch name {
	case "GetService", "GetRequiredService":
	case "GetKeyedService", "GetRequiredKeyedService":
		count = 1
	default:
		return nil
	}
	typ := typeArgument(args, 0, 1)
	if typ == nil || f.csharpArguments(call) != count || !f.csharpProvider(fn.ChildByFieldName("expression")) {
		return nil
	}
	return typ
}

func (f *extraction) csharpProvider(recv *sitter.Node) bool {
	if recv == nil {
		return false
	}
	switch recv.Kind() {
	case "member_access_expression":
		// Common framework properties on application hosts and scopes.
		prop := f.text(recv.ChildByFieldName("name"))
		return prop == "ServiceProvider" || prop == "Services"
	case "identifier":
		name := f.text(recv)
		for p := recv.Parent(); p != nil; p = p.Parent() {
			switch p.Kind() {
			case "method_declaration", "constructor_declaration", "local_function_statement", "lambda_expression", "anonymous_method_expression":
				return f.providerParameter(p.ChildByFieldName("parameters"), name)
			}
		}
	}
	return false
}

func (f *extraction) providerParameter(list *sitter.Node, name string) bool {
	if list == nil {
		return false
	}
	for i, k := uint(0), list.NamedChildCount(); i < k; i++ {
		p := list.NamedChild(i)
		if p.Kind() != "parameter" || f.text(p.ChildByFieldName("name")) != name {
			continue
		}
		typ, rooted := f.csharpType(p.ChildByFieldName("type"))
		switch typ {
		case "System.IServiceProvider", "Microsoft.Extensions.DependencyInjection.ServiceProvider":
			return true
		case "IServiceProvider", "ServiceProvider":
			return !rooted
		}
		break
	}
	return false
}
