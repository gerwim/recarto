package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func fsharpDefinition(m *match, s *Symbol, src []byte) {
	if s.Kind == "method" && hasChild(m.node, "static") {
		s.Dispatch = "static"
	}
	if s.Kind == "constructor" && !startsUpper(s.Name) {
		// The grammar can parse a simple abbreviation (type Count = int)
		// as a single case. F# union cases start with a capital letter.
		s.Name = ""
	}
	if s.Kind != "type" {
		return
	}
	decl := m.name.Parent().Parent()
	switch decl.Kind() {
	case "interface_type_defn":
		s.Kind = "interface"
	case "delegate_type_defn":
		s.Kind = "delegate"
	case "type_extension":
		s.Kind = "impl"
	case "record_type_defn":
		s.Kind = "record"
	case "enum_type_defn":
		s.Kind = "enum"
	case "union_type_defn":
		if cases := decl.ChildByFieldName("block"); cases != nil && cases.NamedChildCount() > 0 {
			first := cases.NamedChild(0).NamedChild(0)
			if first != nil && startsUpper(first.Utf8Text(src)) {
				s.Kind = "union"
			}
		}
	case "anon_type_defn":
		if hasChild(decl, "primary_constr_args") {
			s.Kind = "class"
		} else if hasAbstractMember(decl) {
			s.Kind = "interface"
		}
	}
}

func hasAbstractMember(decl *sitter.Node) bool {
	for i, k := uint(0), decl.NamedChildCount(); i < k; i++ {
		block := decl.NamedChild(i)
		if block.Kind() == "type_extension_elements" {
			if member := block.NamedChild(0); member != nil && hasChild(member, "member_signature") {
				return true
			}
		}
	}
	return false
}

func fsharpReference(e *Edge) {
	if e.Kind == "calls" {
		if i := strings.LastIndexByte(e.DstName, '.'); i >= 0 {
			e.Recv, e.DstName = e.DstName[:i], e.DstName[i+1:]
		}
	}
}
