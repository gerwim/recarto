package parse

import "strings"

func rubyName(name string) string {
	return strings.ReplaceAll(strings.TrimPrefix(name, "::"), "::", ".")
}

func (f *extraction) rubyDefinition(m *match, s *Symbol) {
	if m.name.Kind() == "scope_resolution" {
		s.RecvType = rubyName(f.text(m.name.ChildByFieldName("scope")))
		if name := m.name.ChildByFieldName("name"); name != nil {
			f.setName(s, name)
		}
	}
	if m.name.Kind() == "simple_symbol" {
		s.Name = strings.TrimPrefix(s.Name, ":")
		s.NameByte++
	}
}

func (f *extraction) rubyReference(m *match, e *Edge) {
	if m.receiver == nil {
		if m.reference == "call" {
			f.scriptImport(m, e)
		}
		return
	}
	switch m.receiver.Kind() {
	case "self":
		e.Recv = "this"
	case "constant", "scope_resolution":
		e.Recv = rubyName(e.Recv)
		if e.DstName == "new" {
			e.DstName, e.Recv, e.Syntax = e.Recv[strings.LastIndexByte(e.Recv, '.')+1:], "", "new"
		}
	case "call":
		if f.text(m.receiver.ChildByFieldName("method")) == "new" {
			if t := m.receiver.ChildByFieldName("receiver"); t != nil && (t.Kind() == "constant" || t.Kind() == "scope_resolution") {
				e.Recv = rubyName(f.text(t))
			}
		}
	}
}
