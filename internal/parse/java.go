package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// Java arguments are direct expressions. Count only those children so
// commas in a generic type, lambda or nested invocation stay inside it.
func (f *extraction) javaArguments(n *sitter.Node) int {
	list := n.ChildByFieldName("arguments")
	if list == nil || list.HasError() {
		return -1
	}
	count := 0
	var types []string
	for i, k := uint(0), list.NamedChildCount(); i < k; i++ {
		arg := list.NamedChild(i)
		if arg.IsExtra() {
			continue
		}
		if typ := f.javaArgumentType(arg); typ != "" {
			if types == nil {
				types = make([]string, k)
			}
			types[count] = typ
		}
		count++
	}
	if types != nil {
		if f.ArgumentTypes == nil {
			f.ArgumentTypes = make(map[int][]string)
		}
		f.ArgumentTypes[len(f.Edges)] = types[:count]
	}
	return count
}

func (f *extraction) javaParameters(n *sitter.Node, s *Symbol) *ParameterList {
	switch n.Kind() {
	case "class_declaration":
		// Any declared constructor suppresses the implicit no-arg one.
		body := n.ChildByFieldName("body")
		if body == nil || body.HasError() {
			return nil
		}
		if namedChildOfKind(body, "constructor_declaration") != nil {
			s.Dispatch = "explicit_ctor"
			return nil
		}
		return &ParameterList{}
	case "compact_constructor_declaration":
		// The record header supplies its compact constructor's parameters.
		body := n.Parent()
		if body == nil || body.Kind() != "class_body" {
			return nil
		}
		n = body.Parent()
		if n == nil || n.Kind() != "record_declaration" {
			return nil
		}
	case "method_declaration", "constructor_declaration", "record_declaration":
	default:
		return nil
	}
	list := n.ChildByFieldName("parameters")
	if list == nil || list.HasError() {
		return nil
	}
	var p ParameterList
	for i, k := uint(0), list.NamedChildCount(); i < k; i++ {
		item := list.NamedChild(i)
		if item.IsExtra() || item.Kind() == "receiver_parameter" {
			continue
		}
		switch item.Kind() {
		case "formal_parameter":
			p.Required++
		case "spread_parameter":
			p.Variadic = true
		default:
			return nil
		}
		p.Items = append(p.Items, f.javaParameter(item))
	}
	return &p
}

// A type variable can name an upper bound rather than a class. A
// method's own parameters shadow the enclosing type's. Keep unknown
// and intersection bounds out of typed lookup.
func (f *extraction) javaTypeBound(n *sitter.Node, name string) string {
	for owner := n.Parent(); owner != nil; owner = owner.Parent() {
		params := owner.ChildByFieldName("type_parameters")
		if params == nil {
			continue
		}
		for i, k := uint(0), params.NamedChildCount(); i < k; i++ {
			param := params.NamedChild(i)
			if param.Kind() != "type_parameter" || f.text(namedChildOfKind(param, "type_identifier")) != name {
				continue
			}
			constraint := namedChildOfKind(param, "type_bound")
			if constraint == nil || constraint.HasError() || constraint.NamedChildCount() != 1 {
				return ""
			}
			return f.javaTypeName(constraint.NamedChild(0))
		}
	}
	return name
}
