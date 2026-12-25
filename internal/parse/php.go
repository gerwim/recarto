package parse

import (
	"sort"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func phpName(name string) string {
	return strings.ReplaceAll(strings.TrimPrefix(name, "\\"), "\\", ".")
}

func (f *extraction) phpType(n *sitter.Node) string {
	for n != nil {
		switch n.Kind() {
		case "optional_type", "named_type":
			n = n.NamedChild(0)
		case "qualified_name", "relative_name", "name":
			return f.phpScope(n.StartByte()).qualify(f.text(n), n.Kind() == "relative_name")
		default:
			return ""
		}
	}
	return ""
}

func phpReceiver(recv string) string {
	switch recv {
	case "$this", "self", "static":
		return "this"
	}
	if member, ok := strings.CutPrefix(recv, "$this->"); ok {
		return "this." + member
	}
	return phpName(recv)
}

type phpNamespace struct {
	start   uint
	name    string
	aliases map[string]string
}

// Each namespace statement starts a new import scope, even when it
// reopens an earlier namespace. The unnamed global block also resets it.
func (f *extraction) phpNamespaces(root *sitter.Node) {
	f.php = []phpNamespace{{}}
	for i, count := uint(0), root.NamedChildCount(); i < count; i++ {
		n := root.NamedChild(i)
		if n.Kind() == "namespace_definition" {
			name := phpName(f.text(n.ChildByFieldName("name")))
			f.php = append(f.php, phpNamespace{start: n.StartByte(), name: name})
		}
	}
}

func (f *extraction) phpScope(at uint) *phpNamespace {
	pos := sort.Search(len(f.php), func(i int) bool { return f.php[i].start > at })
	return &f.php[pos-1]
}

// PHP folds only ASCII letters in class names and aliases. In particular,
// Ä and ä are distinct aliases, just as in SQLite's NOCASE lookup.
func phpAlias(name string) string {
	key := []byte(name)
	for i, b := range key {
		if b >= 'A' && b <= 'Z' {
			key[i] = b + ('a' - 'A')
		}
	}
	return string(key)
}

func (scope *phpNamespace) qualify(raw string, relative bool) string {
	name := phpName(raw)
	if strings.HasPrefix(raw, "\\") {
		return name
	}
	first, rest, more := strings.Cut(name, ".")
	if relative {
		name = rest // namespace\T ignores any alias for T.
	} else if target, imported := scope.aliases[phpAlias(first)]; imported {
		if more && target != "" {
			return target + "." + rest
		}
		return target
	}
	if scope.name != "" {
		return scope.name + "." + name
	}
	return name
}

// Keep the spelling and location of the reference for navigation. Recv
// carries the complete target for non-call edges, including any alias
// expansion. An explicit but missing target must not fall back by name.
func (f *extraction) phpReference(m *match, e *Edge) {
	if e.Kind == "calls" {
		e.Recv = phpReceiver(e.Recv)
		return
	}
	scope := f.phpScope(e.StartByte)
	name := m.name
	if p := m.name.Parent(); p != nil && (p.Kind() == "qualified_name" || p.Kind() == "relative_name") {
		name = p
	}
	e.Syntax = "php_type"
	if e.Kind == "imports" {
		e.Recv = phpName(f.text(name))
		f.phpImport(scope, m.node, e)
		return
	}
	if m.node.Kind() == "use_declaration" {
		e.Syntax = "php_trait"
	}
	e.Recv = scope.qualify(f.text(name), name.Kind() == "relative_name")
}

func (f *extraction) phpImport(scope *phpNamespace, clause *sitter.Node, e *Edge) {
	decl := clause.Parent()
	if decl != nil && decl.Kind() == "namespace_use_group" {
		decl = decl.Parent()
		if decl != nil {
			prefix := phpName(f.text(namedChildOfKind(decl, "namespace_name")))
			e.Recv = prefix + "." + e.Recv
		}
	}
	kind := clause.ChildByFieldName("type")
	if kind == nil && decl != nil {
		kind = decl.ChildByFieldName("type")
	}
	// Function and constant imports occupy separate name tables.
	switch strings.ToLower(f.text(kind)) {
	case "function":
		e.Syntax = "php_function"
		return
	case "const":
		e.Syntax = "php_const"
		return
	}
	alias := f.text(clause.ChildByFieldName("alias"))
	if alias == "" {
		alias = e.DstName
	}
	if scope.aliases == nil {
		scope.aliases = make(map[string]string)
	}
	key := phpAlias(alias)
	if prev, seen := scope.aliases[key]; seen && prev != e.Recv {
		scope.aliases[key] = ""
	} else {
		scope.aliases[key] = e.Recv
	}
}
