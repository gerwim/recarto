package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func (f *extraction) csharpDefinition(n *sitter.Node, s *Symbol) {
	s.FileScoped = n.Kind() == "file_scoped_namespace_declaration"
	if s.Kind == "method" || s.Kind == "property" {
		s.Dispatch = csharpDispatch(n, f.src)
	}
}

func (f *extraction) csharpReference(m *match, e *Edge) {
	switch e.Kind {
	case "imports":
		f.csharpImport(m, e)
		return
	case "extends", "calls", "annotates":
		if m.typ != nil {
			// Attributes, bases and constructors can all use namespace aliases.
			// The namespace and the name may be on different lines.
			// A type borrowed for implicit new is outside the call.
			if e.StartByte == m.typ.StartByte() {
				switch m.typ.Kind() {
				case "qualified_name", "alias_qualified_name":
					e.pointAt(m.typ.ChildByFieldName("name"))
				}
			}
			typ := f.csharpType(m.typ)
			if typ == "var" {
				e.DstName = ""
				return
			}
			if i := strings.LastIndexByte(typ, '.'); i >= 0 {
				e.Recv, e.DstName = typ[:i], typ[i+1:]
			} else {
				e.DstName = typ
			}
			return
		}
	}
	if strings.ContainsAny(e.Recv, "<:") {
		e.Recv = f.csharpType(m.receiver)
	} else {
		e.Recv = f.csharpExpand(strings.TrimSuffix(e.Recv, "!"), e.StartByte)
	}
	if m.receiver != nil && e.Kind == "calls" {
		f.csharpExpressionReceiver(m, e)
	}
}

// A using alias is visible in its containing namespace body (or file).
// Keep the span as well as the spelling: sibling namespaces can reuse it.
type csharpAlias struct {
	target     string
	start, end uint
}

func (f *extraction) csharpImport(m *match, e *Edge) {
	e.DstName = csharpType(m.name, f.src)
	alias := f.text(m.node.ChildByFieldName("name"))
	scope := m.node.Parent()
	if alias == "" || e.DstName == "" || scope == nil {
		return
	}
	if f.aliases == nil {
		f.aliases = make(map[string][]csharpAlias)
	}
	f.aliases[alias] = append(f.aliases[alias], csharpAlias{e.DstName, scope.StartByte(), scope.EndByte()})
}

func (f *extraction) csharpType(n *sitter.Node) string {
	name := csharpType(n, f.src)
	if n == nil || f.aliases == nil || strings.HasPrefix(f.text(n), "global::") {
		return name
	}
	return f.csharpExpand(name, n.StartByte())
}

func (f *extraction) csharpExpand(name string, at uint) string {
	if name == "" || f.aliases == nil {
		return name
	}
	first, _, _ := strings.Cut(name, ".")
	aliases := f.aliases[first]
	for i := len(aliases) - 1; i >= 0; i-- {
		if a := aliases[i]; a.start <= at && at < a.end {
			return a.target + name[len(first):]
		}
	}
	return name
}

// A cast or construction can be the receiver directly, without a local
// variable. Limit that type evidence to the invocation itself.
func (f *extraction) csharpExpressionReceiver(m *match, e *Edge) {
	for n := m.receiver; n != nil; n = n.NamedChild(0) {
		var typ *sitter.Node
		switch n.Kind() {
		case "parenthesized_expression", "postfix_unary_expression":
			continue
		case "predefined_type", "generic_name", "alias_qualified_name":
			e.Syntax = "type_hint"
			return
		case "identifier":
			// A capitalized name can be a property as well as a type.
			// Still try its binding, but avoid guessing unrelated instance
			// methods for external APIs such as JsonSerializer.Serialize.
			if startsUpper(e.Recv) {
				e.Syntax = "type_hint"
			}
			return
		case "object_creation_expression", "cast_expression":
			typ = n.ChildByFieldName("type")
		case "as_expression":
			typ = n.ChildByFieldName("right")
		default:
			return
		}
		if name := f.csharpType(typ); name != "" && e.Recv != "" {
			f.Bindings = append(f.Bindings, TypeBinding{
				Name: e.Recv, TypeName: name, StartByte: e.StartByte, ScopeEnd: m.node.EndByte(),
			})
		}
		return
	}
}

// An extension method is static but callable on an instance. Plain static
// methods are not candidates for unrelated receivers (e.g. LINQ .Where()
// must not lead to an unrelated class's static Where helper).
func csharpDispatch(n *sitter.Node, src []byte) string {
	if !hasModifier(n, "static", src) {
		return ""
	}
	if params := n.ChildByFieldName("parameters"); params != nil {
		for i, k := uint(0), params.NamedChildCount(); i < k; i++ {
			p := params.NamedChild(i)
			if p.Kind() == "parameter" {
				if hasModifier(p, "this", src) {
					return "extension"
				}
				break
			}
		}
	}
	return "static"
}

func hasModifier(n *sitter.Node, want string, src []byte) bool {
	for i, k := uint(0), n.NamedChildCount(); i < k; i++ {
		c := n.NamedChild(i)
		if c.Kind() == "modifier" && c.Utf8Text(src) == want {
			return true
		}
	}
	return false
}

func csharpType(n *sitter.Node, src []byte) string {
	for n != nil {
		switch n.Kind() {
		case "nullable_type":
			n = n.ChildByFieldName("type")
		case "generic_name":
			n = n.NamedChild(0)
		case "qualified_name", "member_access_expression":
			field := "qualifier"
			if n.Kind() == "member_access_expression" {
				field = "expression"
			}
			left := csharpType(n.ChildByFieldName(field), src)
			right := csharpType(n.ChildByFieldName("name"), src)
			if left != "" && right != "" {
				return left + "." + right
			}
			return right
		case "alias_qualified_name":
			alias := n.ChildByFieldName("alias")
			n = n.ChildByFieldName("name")
			if alias != nil && alias.Utf8Text(src) != "global" {
				return alias.Utf8Text(src) + "." + csharpType(n, src)
			}
		default:
			return n.Utf8Text(src)
		}
	}
	return ""
}

// A C# top-level function or variable belongs to the implicit Main, which
// ends before any following type declarations. Cache the boundary for files
// with many such declarations.
func (f *extraction) scopeEnd(scope *sitter.Node) uint {
	if f.Language != "csharp" || scope.Kind() != "compilation_unit" {
		return scope.EndByte()
	}
	if f.globalEnd == 0 {
		f.globalEnd = scope.EndByte()
		for i := scope.NamedChildCount(); i > 0; i-- {
			if child := scope.NamedChild(i - 1); child.Kind() == "global_statement" {
				f.globalEnd = child.EndByte()
				break
			}
		}
	}
	return f.globalEnd
}
