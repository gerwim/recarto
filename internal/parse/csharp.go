package parse

import (
	"strconv"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func (f *extraction) csharpDefinition(n *sitter.Node, s *Symbol) {
	s.FileScoped = n.Kind() == "file_scoped_namespace_declaration"
	s.Parameters = f.csharpParameters(n)
	f.csharpResults(n, s)
	switch s.Kind {
	case "method", "property", "constructor":
		s.Dispatch = f.csharpDispatch(n)
		s.Private = s.Kind == "method" && f.csharpPrivate(n)
	case "class", "interface", "record", "struct":
		s.Dispatch = csharpPartial(n, f.src)
		if s.Kind != "interface" {
			f.csharpImplicitConstructor(n, s)
		}
	}
}

// Class, struct and record methods are private by default. Interfaces
// default to public. A private protected method can still be visible to
// derived types in the assembly, so leave that case open.
func (f *extraction) csharpPrivate(n *sitter.Node) bool {
	private := false
	for i, k := uint(0), n.NamedChildCount(); i < k; i++ {
		child := n.NamedChild(i)
		if child.Kind() != "modifier" {
			continue
		}
		switch f.text(child) {
		case "private":
			private = true
		case "public", "internal", "protected":
			return false
		}
	}
	if private {
		return true
	}
	if list := n.Parent(); list != nil && list.Kind() == "declaration_list" {
		if owner := list.Parent(); owner != nil {
			switch owner.Kind() {
			case "class_declaration", "struct_declaration", "record_declaration":
				return true
			}
		}
	}
	return false
}

// A partial type shares members across declarations of the same kind,
// qualified name and arity. Include every enclosing type, since A<T>.B
// and A.B have the same graph name. Never merge file-local definitions.
func csharpPartial(n *sitter.Node, src []byte) string {
	var parts strings.Builder
	for p := n; p != nil; p = p.Parent() {
		switch p.Kind() {
		case "class_declaration", "struct_declaration", "interface_declaration", "record_declaration":
		default:
			continue
		}
		if !hasModifier(p, "partial", src) || hasModifier(p, "file", src) {
			return ""
		}
		arity := 0
		for i, k := uint(0), p.NamedChildCount(); i < k; i++ {
			if list := p.NamedChild(i); list.Kind() == "type_parameter_list" {
				for j, end := uint(0), list.NamedChildCount(); j < end; j++ {
					if list.NamedChild(j).Kind() == "type_parameter" {
						arity++
					}
				}
				break
			}
		}
		if parts.Len() == 0 {
			parts.WriteString("partial")
		}
		parts.WriteByte(':')
		parts.WriteString(strings.TrimSuffix(p.Kind(), "_declaration"))
		if p.Kind() == "record_declaration" && hasChild(p, "struct") {
			parts.WriteString(" struct")
		}
		parts.WriteByte(':')
		parts.WriteString(strconv.Itoa(arity))
	}
	return parts.String()
}

func (f *extraction) csharpReference(m *match, e *Edge) {
	if e.Kind == "calls" {
		e.ArgCount = f.csharpArguments(m.node)
		e.CallEnd = m.node.EndByte()
	}
	if m.reference == "creation" && m.typ == nil {
		var use ArgumentUse
		m.typ = f.csharpTarget(m.node, 0, &use)
		if m.typ == nil {
			if use.ParentEnd > e.CallEnd && use.Position >= 0 {
				use.Creation = *e
				f.Arguments = append(f.Arguments, use)
			}
			return
		}
	}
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
			typ, rooted := f.csharpType(m.typ)
			e.Rooted = rooted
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
		e.Recv, e.Rooted = f.csharpType(m.receiver)
	} else {
		e.Recv, e.Rooted = f.csharpExpand(strings.TrimSuffix(e.Recv, "!"), e.StartByte)
	}
	if m.receiver != nil && e.Kind == "calls" {
		f.csharpExpressionReceiver(m, e)
	}
}

// A using alias is visible in its containing namespace body (or file).
// Keep the span as well as the spelling: sibling namespaces can reuse it.
type csharpAlias struct {
	target     string
	rooted     bool
	start, end uint
}

func (f *extraction) csharpImport(m *match, e *Edge) {
	e.DstName, e.Rooted = f.csharpPath(m.name)
	if e.DstName != "" {
		f.addCSharpAlias(m.node.Parent(), f.text(m.node.ChildByFieldName("name")), e.DstName, e.Rooted)
	}
}

// An empty target denotes an extern alias. It names an assembly and
// applies only to the alias-qualified syntax (Assembly::Namespace.Type).
func (f *extraction) addCSharpAlias(scope *sitter.Node, alias, target string, rooted bool) {
	if alias == "" || scope == nil {
		return
	}
	if f.aliases == nil {
		f.aliases = make(map[string][]csharpAlias)
	}
	f.aliases[alias] = append(f.aliases[alias], csharpAlias{target, rooted, scope.StartByte(), scope.EndByte()})
}

// Within a block namespace the grammar treats "extern alias X;" as a
// field of type alias. Recover the directive only at namespace scope.
func (f *extraction) csharpExternField(m *match) bool {
	if m.bindingKind != "bind.member" || f.text(m.typ) != "alias" {
		return false
	}
	field := ancestor(m.binding, "field_declaration")
	if field == nil || !hasModifier(field, "extern", f.src) {
		return false
	}
	scope := field.Parent()
	if scope == nil || scope.Parent() == nil || scope.Parent().Kind() != "namespace_declaration" {
		return false
	}
	f.addCSharpAlias(scope, f.text(m.binding), "", true)
	return true
}

func (f *extraction) csharpAlias(name string, at uint) *csharpAlias {
	aliases := f.aliases[name]
	for i := len(aliases) - 1; i >= 0; i-- {
		if a := &aliases[i]; a.start <= at && at < a.end {
			return a
		}
	}
	return nil
}

func (f *extraction) csharpType(n *sitter.Node) (string, bool) {
	name, rooted := f.csharpPath(n)
	if rooted || n == nil {
		return name, rooted
	}
	return f.csharpExpand(name, n.StartByte())
}

func (f *extraction) csharpExpand(name string, at uint) (string, bool) {
	if name == "" || f.aliases == nil {
		return name, false
	}
	first, _, _ := strings.Cut(name, ".")
	if a := f.csharpAlias(first, at); a != nil && a.target != "" {
		return a.target + name[len(first):], a.rooted
	}
	return name, false
}

// A cast or construction can be the receiver directly, without a local
// variable. Limit that type evidence to the invocation itself.
func (f *extraction) csharpExpressionReceiver(m *match, e *Edge) {
	n := unwrapCSharpExpression(m.receiver)
	if n == nil {
		return
	}
	var typ *sitter.Node
	switch n.Kind() {
	case "member_access_expression", "conditional_access_expression":
		e.Member = f.csharpMemberAccess(n)
		return
	case "invocation_expression", "await_expression", "element_access_expression":
		// A root on the factory or indexer says nothing about the
		// result type in Alias.Build().Run().
		e.Rooted = false
		if n.Kind() == "invocation_expression" {
			typ = f.csharpServiceResult(n)
		}
		if typ == nil {
			f.csharpResultUse(n, e.Recv, e.StartByte, e.StartByte+1)
			return
		}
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
	if name, rooted := f.csharpType(typ); name != "" && e.Recv != "" {
		f.Bindings = append(f.Bindings, TypeBinding{
			Name: e.Recv, TypeName: name, Rooted: rooted, StartByte: e.StartByte, ScopeEnd: m.node.EndByte(),
		})
	}
}

// An extension method is static but callable on an instance. Plain static
// methods are not candidates for unrelated receivers (e.g. LINQ .Where()
// must not lead to an unrelated class's static Where helper).
func (f *extraction) csharpDispatch(n *sitter.Node) string {
	// void ISink.Post(...) implements the contract. It cannot be
	// invoked by its simple name, even within the implementing class.
	static := hasModifier(n, "static", f.src)
	if spec := namedChildOfKind(n, "explicit_interface_specifier"); spec != nil {
		for i, k := uint(0), spec.NamedChildCount(); !static && i < k; i++ {
			typ := spec.NamedChild(i)
			if typ.IsExtra() {
				continue
			}
			name, rooted := f.csharpType(typ)
			if rooted {
				return "explicit:global::" + name
			}
			return "explicit:" + name
		}
		// Static implementations never describe an instance receiver.
		return "explicit:"
	}
	if !static {
		return ""
	}
	if params := n.ChildByFieldName("parameters"); params != nil {
		for i, k := uint(0), params.NamedChildCount(); i < k; i++ {
			p := params.NamedChild(i)
			if p.Kind() == "parameter" {
				if hasModifier(p, "this", f.src) {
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

// Keep the root marker separate from the normalized type path. Neither
// global:: nor an extern assembly should be rebound by a local using alias.
func (f *extraction) csharpPath(n *sitter.Node) (name string, absolute bool) {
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
			left, rooted := f.csharpPath(n.ChildByFieldName(field))
			right, _ := f.csharpPath(n.ChildByFieldName("name"))
			if left != "" && right != "" {
				return left + "." + right, rooted
			}
			return right, rooted
		case "alias_qualified_name":
			alias := f.text(n.ChildByFieldName("alias"))
			a := f.csharpAlias(alias, n.StartByte())
			right, _ := f.csharpPath(n.ChildByFieldName("name"))
			if alias == "global" || a != nil && a.target == "" {
				return right, true
			}
			if alias != "" {
				return alias + "." + right, false
			}
			return right, false
		default:
			return f.text(n), false
		}
	}
	return "", false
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
