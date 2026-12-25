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
	if m.reference == "extends" {
		if p := m.name.Parent(); p != nil && p.Kind() == "scope_resolution" {
			e.Rooted = strings.HasPrefix(f.text(p), "::")
			e.Recv = rubyName(f.text(p.ChildByFieldName("scope")))
		}
		return
	}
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
		if e.DstName == "new" {
			// Keep the method position, but look up the class with
			// the same path and root as a superclass reference.
			e.Syntax, e.Rooted = "new", strings.HasPrefix(e.Recv, "::")
			e.DstName, e.Recv = e.Recv, ""
			if name := m.receiver.ChildByFieldName("name"); name != nil {
				e.DstName = f.text(name)
				e.Recv = rubyName(f.text(m.receiver.ChildByFieldName("scope")))
			}
		} else {
			e.Recv = rubyName(e.Recv)
		}
	case "call":
		if f.text(m.receiver.ChildByFieldName("method")) == "new" {
			if t := m.receiver.ChildByFieldName("receiver"); t != nil && (t.Kind() == "constant" || t.Kind() == "scope_resolution") {
				e.Recv = rubyName(f.text(t))
			}
		}
	}
}
