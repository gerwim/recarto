package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// cName follows declarators, never parameter lists or type arguments. For
// C++ names it also returns the enclosing path: io::Reader<T>::read yields
// ("io.Reader", "read"). The node retains the leaf's exact source location.
func cName(n *sitter.Node, src []byte) (string, *sitter.Node) {
	var scope []string
	for n != nil {
		switch n.Kind() {
		case "identifier", "type_identifier", "field_identifier", "namespace_identifier", "destructor_name", "operator_name":
			return strings.Join(scope, "."), n
		case "function_declarator", "pointer_declarator", "array_declarator", "init_declarator", "attributed_declarator":
			n = n.ChildByFieldName("declarator")
		case "reference_declarator", "parenthesized_declarator":
			n = n.NamedChild(0)
		case "qualified_identifier":
			if part := n.ChildByFieldName("scope"); part != nil {
				// Recovery can swallow a template class body into the
				// qualifier of a call and present it as a definition.
				if part.Kind() == "dependent_name" && part.HasError() && strings.Contains(part.Utf8Text(src), "{") {
					return "", nil
				}
				if part.Kind() == "template_type" {
					part = part.ChildByFieldName("name")
				}
				if part != nil {
					scope = append(scope, part.Utf8Text(src))
				}
			}
			n = n.ChildByFieldName("name")
		case "template_type", "template_function", "template_method", "struct_specifier", "class_specifier", "enum_specifier", "union_specifier":
			n = n.ChildByFieldName("name")
		default:
			return "", nil
		}
	}
	return "", nil
}

func (f *extraction) cDefinition(m *match, s *Symbol) *sitter.Node {
	n := m.node
	switch s.Kind {
	case "namespace":
		s.Name = strings.ReplaceAll(s.Name, "::", ".")
	case "function", "type":
		scope, name := cName(m.name, f.src)
		if name == nil {
			return nil
		}
		f.setName(s, name)
		if s.Kind == "function" {
			s.RecvType = scope
			if f.Language == "cpp" {
				s.Parameters = f.cppParameters(m.name)
			}
			if scope != "" || insideClass(n, f.Language == "cpp") {
				s.Kind = "method"
				if n.ChildByFieldName("type") == nil && name.Kind() == "identifier" {
					s.Kind = "constructor"
				}
			}
		} else if t := n.ChildByFieldName("type"); t != nil && t.ChildByFieldName("body") != nil {
			// typedef struct Node {...} Node; is one definition, not two.
			// An anonymous tag takes its name from the alias.
			tag := f.text(t.ChildByFieldName("name"))
			if tag == "" || tag == s.Name {
				s.Kind = strings.TrimSuffix(t.Kind(), "_specifier")
			}
		}
	case "struct", "class", "union", "enum":
		p := n.Parent()
		if p != nil && p.Kind() == "type_definition" && f.text(p.ChildByFieldName("declarator")) == s.Name {
			return nil
		}
		if f.Language == "cpp" && m.name.Parent().Kind() == "template_type" {
			n = cppSpecialization(p)
			if n == nil {
				return nil
			}
		}
	case "declaration":
		// A pure virtual declaration is also the method on its interface.
		if value := n.ChildByFieldName("default_value"); f.text(value) == "0" {
			s.Kind = "method"
		}
	}
	for p := n.Parent(); p != nil && p.Kind() == "template_declaration"; p = p.Parent() {
		n = p
	}
	return n
}

// A use of Box<int> beside a block can look like a type definition
// during edits. Require the template declaration around the body.
func cppSpecialization(parent *sitter.Node) *sitter.Node {
	if parent != nil && parent.Kind() == "declaration" {
		parent = parent.Parent()
	}
	if parent == nil || parent.Kind() != "template_declaration" {
		return nil
	}
	return parent
}

func insideClass(n *sitter.Node, cpp bool) bool {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "template_declaration":
		case "preproc_if", "preproc_ifdef", "preproc_elif", "preproc_elifdef", "preproc_else":
			// Each alternative remains in its enclosing C++ class.
			if !cpp {
				return false
			}
		default:
			return p.Kind() == "field_declaration_list"
		}
	}
	return false
}

func (f *extraction) cReference(m *match, e *Edge) {
	if f.Language == "cpp" && m.reference == "call" {
		e.ArgCount = f.cppArity(m.node.ChildByFieldName("arguments"), false)
	}
	switch {
	case m.reference == "import":
		if m.name.Kind() == "system_lib_string" {
			e.DstName = strings.Trim(e.DstName, "<>")
		}
	case m.typ != nil:
		_, name := cName(m.typ, f.src)
		e.DstName = f.text(name)
	case m.name.Kind() == "qualified_identifier":
		scope, name := cName(m.name, f.src)
		e.DstName, e.Recv = f.text(name), scope
	default:
		e.Recv = strings.TrimPrefix(e.Recv, "this->")
	}
}

func (f *extraction) cBinding(m *match, b *TypeBinding) {
	switch m.binding.Kind() {
	case "function_declarator", "array_declarator":
		b.Name = ""
		return
	}
	_, name := cName(m.binding, f.src)
	_, typ := cName(m.typ, f.src)
	b.Name, b.TypeName = f.text(name), f.text(typ)
}
