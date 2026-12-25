package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// jvmType peels generic and qualified types without turning an argument
// (Item in pkg.Reader<Item>) into a second receiver or supertype.
func jvmType(n *sitter.Node) *sitter.Node {
	for n != nil {
		switch n.Kind() {
		case "identifier", "type_identifier":
			return n
		case "generic_type", "nullable_type":
			n = n.NamedChild(0)
		case "user_type", "stable_type_identifier", "scoped_type_identifier":
			var last *sitter.Node
			for i, k := uint(0), n.NamedChildCount(); i < k; i++ {
				c := n.NamedChild(i)
				if c.Kind() == "identifier" || c.Kind() == "type_identifier" {
					last = c
				}
			}
			n = last
		default:
			return nil
		}
	}
	return nil
}

func (f *extraction) jvmDefinition(n *sitter.Node, s *Symbol) {
	if f.Language == "java" {
		s.Parameters = f.javaParameters(n, s)
	}
	switch s.Kind {
	case "namespace":
		// Scala also has braced packages. Their children already get the
		// prefix by containment, and the next package starts a new scope.
		s.FileScoped = n.ChildByFieldName("body") == nil
	case "function":
		if p := n.Parent(); p != nil {
			switch p.Kind() {
			case "template_body", "class_body", "enum_class_body", "enum_body":
				s.Kind = "method"
			}
		}
	case "class":
		if f.Language == "kotlin" && hasChild(n, "enum_class_body") {
			s.Kind = "enum"
		}
	}
	if f.Language == "kotlin" {
		f.kotlinDeclaration(n, s)
	}
}

func (f *extraction) jvmReference(m *match, e *Edge) {
	if f.Language == "kotlin" && e.Kind == "imports" {
		// Backticks delimit an identifier here, not a quoted filename.
		e.Syntax, e.DstName = "kotlin_import", f.text(m.name)
		e.Recv = f.kotlinPath(m.name.Parent())
		if hasChild(m.node, "*") {
			e.Recv += ".*"
		}
		return
	}
	if m.typ != nil {
		typ := jvmType(m.typ)
		e.DstName = f.text(typ)
		e.pointAt(typ)
		if f.Language == "java" {
			if qualified := f.javaTypeName(m.typ); qualified != e.DstName {
				e.Recv = strings.TrimSuffix(qualified, "."+e.DstName)
			}
		}
	}
	if f.Language == "java" && e.Kind == "calls" && e.DstName != "" {
		e.ArgCount = f.javaArguments(m.node)
	}
	e.Recv = strings.TrimPrefix(e.Recv, "this.")
}

// Join the identifier nodes so whitespace, comments and aliases never
// become part of the name. Keep Outer.Factory together for type lookup
// while ignoring the type arguments of generic receivers.
func (f *extraction) kotlinPath(n *sitter.Node) string {
	if n == nil || n.Kind() != "qualified_identifier" && n.Kind() != "user_type" {
		return ""
	}
	var b strings.Builder
	for i, count := uint(0), n.NamedChildCount(); i < count; i++ {
		if part := n.NamedChild(i); part.Kind() == "identifier" {
			if b.Len() > 0 {
				b.WriteByte('.')
			}
			b.WriteString(f.text(part))
		}
	}
	return b.String()
}

func (f *extraction) kotlinDeclaration(n *sitter.Node, s *Symbol) {
	if s.Kind == "namespace" {
		s.Name = f.kotlinPath(namedChildOfKind(n, "qualified_identifier"))
	}
	if s.Kind != "method" && s.Kind != "property" {
		return
	}
	body := n.Parent()
	if body == nil || body.Kind() != "class_body" {
		return
	}
	if owner := body.Parent(); owner != nil {
		switch owner.Kind() {
		case "object_declaration":
			s.Dispatch = "object"
		case "object_literal":
			// A method of an anonymous object can have a property in
			// its qualified name. That property is not a receiver type.
			if kotlinPropertyScope(owner.Parent()) != nil {
				s.Dispatch = "anonymous"
			}
		case "companion_object":
			// A named companion is already a declaration. An unnamed
			// companion shares its enclosing type's display name.
			s.Dispatch = "object"
			if owner.ChildByFieldName("name") == nil {
				s.Dispatch = "companion"
			}
		}
	}
}

// An indexed property is itself a declaration, but its binding remains
// visible to sibling functions outside the property's initializer.
func kotlinBinding(name *sitter.Node, b *TypeBinding) {
	decl := name.Parent()
	if decl == nil || decl.Kind() != "variable_declaration" {
		return
	}
	if scope := kotlinPropertyScope(decl.Parent()); scope != nil {
		b.StartByte, b.ScopeEnd = scope.StartByte(), scope.EndByte()
	}
}

// Match the importable property declarations in kotlin.scm. A companion
// can be referenced from the class containing it.
func kotlinPropertyScope(property *sitter.Node) *sitter.Node {
	if property == nil || property.Kind() != "property_declaration" {
		return nil
	}
	body := property.Parent()
	if body == nil || body.Kind() == "source_file" {
		return body
	}
	if body.Kind() == "class_body" {
		if owner := body.Parent(); owner != nil {
			switch owner.Kind() {
			case "object_declaration":
				return owner
			case "companion_object":
				return owner.Parent()
			}
		}
	}
	return nil
}
