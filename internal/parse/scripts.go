package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

func (f *extraction) luaDefinition(m *match, s *Symbol) {
	s.RecvType = f.text(m.owner)
	if m.node.Kind() == "field" {
		// In local mod = {run = function() ... end}, mod is the first
		// variable of the assignment containing the table.
		table := m.node.Parent()
		if values := table.Parent(); values != nil && values.Kind() == "expression_list" && values.NamedChild(0).Id() == table.Id() {
			if assign := values.Parent(); assign != nil && assign.Kind() == "assignment_statement" {
				if vars := assign.NamedChild(0); vars != nil && vars.NamedChildCount() == 1 {
					s.RecvType = f.text(vars.NamedChild(0))
				}
			}
		}
	}
	if s.Kind == "method" && s.RecvType != "" {
		f.Bindings = append(f.Bindings, TypeBinding{Name: "self", TypeName: s.RecvType, StartByte: m.node.StartByte()})
	}
}

// A few languages express imports as ordinary calls. Accept only literal
// arguments. Interpolation and dynamic source paths have no static target.
func (f *extraction) scriptImport(m *match, e *Edge) {
	if f.Language == "r" {
		e.DstName = unquoteImport(e.DstName)
	}
	if e.Recv != "" {
		return
	}
	var arg *sitter.Node
	switch f.Language {
	case "bash":
		if e.DstName != "source" && e.DstName != "." {
			return
		}
		arg = m.node.ChildByFieldName("argument")
	case "ruby", "lua", "r":
		switch f.Language + "." + e.DstName {
		case "ruby.require", "ruby.require_relative", "ruby.load", "lua.require", "lua.dofile",
			"r.library", "r.require", "r.source":
		default:
			return
		}
		if args := m.node.ChildByFieldName("arguments"); args != nil {
			arg = args.NamedChild(0)
			if f.Language == "r" && arg != nil {
				arg = arg.ChildByFieldName("value")
			}
		}
	}
	e.Kind, e.DstName = "imports", ""
	if arg == nil {
		return
	}
	switch arg.Kind() {
	case "word", "raw_string":
		e.DstName = unquoteImport(f.text(arg))
	case "identifier":
		if f.Language == "r" && f.text(m.name) != "source" {
			e.DstName = f.text(arg)
		}
	case "string":
		if f.Language == "r" {
			e.DstName = unquoteImport(f.text(arg))
		} else if arg.NamedChildCount() == 1 && arg.NamedChild(0).Kind() == "string_content" {
			e.DstName = f.text(arg.NamedChild(0))
		}
	}
}
