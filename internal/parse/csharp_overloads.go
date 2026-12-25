package parse

import (
	"math"
	"strconv"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Write ordinary identifiers in their escaped C# form. Only predefined
// types can be compared across files or unrelated owners. In particular
// a user-defined @int must never be treated as the built-in int.
func (f *extraction) csharpOverloadType(n *sitter.Node, depth int) string {
	if n == nil || n.HasError() || depth > maxElementDepth {
		return ""
	}
	switch n.Kind() {
	case "predefined_type":
		return f.text(n)
	case "identifier":
		if n.EndByte()-n.StartByte() <= 128 {
			name := f.text(n)
			if name != "" && name != "var" && name != "dynamic" && f.csharpAlias(name, n.StartByte()) == nil {
				return "@" + strings.TrimPrefix(name, "@")
			}
		}
	case "nullable_type":
		base := f.csharpOverloadType(n.ChildByFieldName("type"), depth+1)
		// Nullable reference annotations are not part of the signature.
		if base == "" || base == "string" || base == "object" || strings.HasSuffix(base, "]") {
			return base
		}
		return base + "?"
	case "array_type":
		rank := n.ChildByFieldName("rank")
		if rank != nil && rank.NamedChildCount() == 0 && rank.ChildCount() >= 2 && rank.ChildCount() <= 33 {
			if base := f.csharpOverloadType(n.ChildByFieldName("type"), depth+1); base != "" {
				return base + "[" + strings.Repeat(",", int(rank.ChildCount())-2) + "]"
			}
		}
	}
	return ""
}

// Reject the entire positional comparison for named or by-reference
// arguments, recovered generic commas and explicit generic invocations.
func (f *extraction) csharpArgumentTypes(m *match, count int) []string {
	list := m.node.ChildByFieldName("arguments")
	if list == nil || count > 64 || m.name == nil || m.name.Parent() == nil || m.name.Parent().Kind() == "generic_name" {
		return nil
	}
	var types []string
	var checked, self bool
	pos := 0
	for i, k := uint(0), list.NamedChildCount(); i < k; i++ {
		arg := list.NamedChild(i)
		if arg.IsExtra() {
			continue
		}
		if pos >= count || arg.Kind() != "argument" || arg.ChildCount() != 1 {
			return nil
		}
		typ := f.csharpArgumentType(unwrapCSharpExpression(arg.NamedChild(0)))
		if strings.HasPrefix(typ, "@") {
			if !checked {
				checked, self = true, f.csharpSelfCall(m)
			}
			if !self {
				typ = ""
			}
		}
		if typ != "" {
			if types == nil {
				types = make([]string, count)
			}
			types[pos] = typ
		}
		pos++
	}
	return types
}

// A method's type parameter can shadow an enclosing name. Even a
// non-generic caller needs the resolver to verify the shared owner.
func (f *extraction) csharpSelfCall(m *match) bool {
	if m.receiver != nil && f.text(m.receiver) != "this" {
		return false
	}
	p := m.node.Parent()
	for depth := 0; p != nil && depth < 64; depth++ {
		switch p.Kind() {
		case "method_declaration", "constructor_declaration":
			return p.ChildByFieldName("type_parameters") == nil
		case "local_function_statement", "lambda_expression", "anonymous_method_expression":
			return false
		}
		p = p.Parent()
	}
	return false
}

func (f *extraction) csharpArgumentType(n *sitter.Node) string {
	if n == nil || n.IsMissing() || n.EndByte() <= n.StartByte() {
		return ""
	}
	switch n.Kind() {
	case "identifier":
		return f.csharpVariableType(n)
	case "cast_expression", "default_expression", "object_creation_expression":
		return f.csharpOverloadType(n.ChildByFieldName("type"), 0)
	case "member_access_expression":
		return f.csharpNullableValue(n, "Value")
	case "invocation_expression":
		return f.csharpNullableValue(n.ChildByFieldName("function"), "GetValueOrDefault")
	case "boolean_literal":
		return "bool"
	case "character_literal":
		return "char"
	case "string_literal", "verbatim_string_literal", "raw_string_literal":
		// A literal with the u8 suffix is a byte span.
		if f.src[n.EndByte()-1] == '"' {
			return "string"
		}
	case "integer_literal":
		if n.EndByte()-n.StartByte() <= 128 {
			return csharpIntegerType(f.text(n))
		}
	case "real_literal":
		switch f.src[n.EndByte()-1] {
		case 'f', 'F':
			return "float"
		case 'm', 'M':
			return "decimal"
		default:
			return "double"
		}
	}
	return ""
}

// Nullable<T>.Value and both GetValueOrDefault overloads return T.
// Check the receiver itself. A property with this spelling on an
// arbitrary class, or conditional access, supplies no such evidence.
func (f *extraction) csharpNullableValue(n *sitter.Node, name string) string {
	if n == nil || n.Kind() != "member_access_expression" || f.text(n.ChildByFieldName("name")) != name {
		return ""
	}
	if recv := unwrapCSharpExpression(n.ChildByFieldName("expression")); recv != nil && recv.Kind() == "identifier" {
		if typ, ok := strings.CutSuffix(f.csharpVariableType(recv), "?"); ok && !strings.HasPrefix(typ, "@") {
			return typ
		}
	}
	return ""
}

func (f *extraction) csharpOverloadHint(m *match, b TypeBinding) {
	decl := m.binding.Parent()
	if decl == nil {
		return
	}
	switch m.bindingKind {
	case "bind.name":
		if decl.Kind() != "parameter" {
			return
		}
		list := decl.Parent()
		if list == nil || list.Parent() == nil || list.HasError() {
			return
		}
		b.StartByte, b.ScopeEnd = list.EndByte(), list.Parent().EndByte()
	case "bind.local":
		switch decl.Kind() {
		case "variable_declarator":
			b.StartByte = decl.EndByte()
		case "foreach_statement":
		default:
			return
		}
	default:
		return
	}
	if b.StartByte >= b.ScopeEnd {
		return
	}
	b.Name = strings.TrimPrefix(b.Name, "@")
	b.TypeName = f.csharpOverloadType(m.typ, 0)
	if b.TypeName != "" {
		f.rememberOverloadHint(b)
	}
}

// A nested function or lambda has its own scope. Never infer a field
// or local from a matching parameter in an outer scope.
func (f *extraction) csharpVariableType(arg *sitter.Node) string {
	name := strings.TrimPrefix(f.text(arg), "@")
	if len(f.overloadHints[name]) == 0 {
		return ""
	}
	p := arg.Parent()
	for depth := 0; p != nil && depth < 64; depth++ {
		switch p.Kind() {
		case "lambda_expression", "anonymous_method_expression", "query_expression":
			return ""
		case "method_declaration", "constructor_declaration", "local_function_statement":
			return f.localArgumentType(name, arg, p.StartByte())
		}
		p = p.Parent()
	}
	return ""
}

func csharpIntegerType(text string) string {
	literal := strings.ToLower(strings.ReplaceAll(text, "_", ""))
	digits := strings.TrimRight(literal, "ul")
	suffix := literal[len(digits):]
	base := 10 // A leading zero is still decimal in C#.
	if strings.HasPrefix(digits, "0x") || strings.HasPrefix(digits, "0b") {
		base = 0
	}
	n, err := strconv.ParseUint(digits, base, 64)
	switch {
	case err != nil:
		return ""
	case suffix == "" && n <= math.MaxInt32:
		return "int"
	case (suffix == "" || suffix == "u") && n <= math.MaxUint32:
		return "uint"
	case (suffix == "" || suffix == "l") && n <= math.MaxInt64:
		return "long"
	default:
		return "ulong"
	}
}
