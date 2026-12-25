package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// An explicit type import constrains a receiver even when that type is
// external. Do not treat a wildcard or a static member as a type import.
func (f *extraction) javaTypeImports(root *sitter.Node) map[string]string {
	byName := make(map[string]string)
	for i, k := uint(0), root.NamedChildCount(); i < k; i++ {
		n := root.NamedChild(i)
		if n.Kind() != "import_declaration" || n.HasError() || hasChild(n, "static") || hasChild(n, "asterisk") {
			continue
		}
		path := namedChildOfKind(n, "scoped_identifier")
		if path == nil {
			continue
		}
		leaf := f.text(path.ChildByFieldName("name"))
		full := f.text(path)
		if leaf == "" || strings.ContainsAny(full, " \t\r\n/") {
			continue
		}
		if prev, seen := byName[leaf]; seen && prev != full {
			full = ""
		}
		byName[leaf] = full
	}
	if len(byName) == 0 {
		return nil
	}
	// A nested type can hide the imported type. Do not force one target
	// when the same spelling occurs in both roles in a file.
	for i := range f.Symbols {
		s := &f.Symbols[i]
		switch s.Kind {
		case "class", "interface", "record", "enum":
			delete(byName, s.Name)
		}
	}
	return byName
}

func (f *extraction) javaImports(root *sitter.Node) {
	byName := f.javaTypeImports(root)
	if len(byName) == 0 {
		return
	}
	expand := func(name string) string {
		head, tail, nested := strings.Cut(name, ".")
		full := byName[head]
		if full != "" && nested {
			return full + "." + tail
		}
		return full
	}
	variables := make(map[string]bool)
	for i := range f.Bindings {
		b := &f.Bindings[i]
		if full := expand(b.TypeName); full != "" {
			b.TypeName, b.Rooted = full, true
		}
		if byName[b.Name] != "" {
			variables[b.Name] = true
		}
	}
	for i := range f.Edges {
		e := &f.Edges[i]
		switch {
		case e.Kind == "calls" && e.Syntax == "":
			if full := byName[e.Recv]; full != "" && !variables[e.Recv] {
				e.Recv, e.Rooted = full, true
			}
		case e.Kind == "imports" || e.Kind == "extends" || e.Kind == "implements" || e.Syntax == "new":
			if e.Recv != "" {
				if full := expand(e.Recv); full != "" {
					e.Recv, e.Rooted = full, true
				}
			} else if full := byName[e.DstName]; full != "" {
				e.Recv, e.Rooted = strings.TrimSuffix(full, "."+e.DstName), true
			}
		}
	}
}

// Keep the qualifier on Map.Entry<K,V>. Peeling this to Entry could
// select an unrelated Entry import in the same file.
func (f *extraction) javaTypeName(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	if n.Kind() == "generic_type" {
		n = n.NamedChild(0)
	}
	if n == nil {
		return ""
	}
	if n.Kind() == "scoped_type_identifier" {
		if path := f.text(n); !strings.ContainsAny(path, " \t\r\n/<>@") {
			return path
		}
	}
	return f.text(jvmType(n))
}
