package parse

import (
	"fmt"
	"strings"
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Symbol is a definition (function, method, class, …) with its byte/line span.
type Symbol struct {
	Kind          string
	Name          string
	QualifiedName string
	RecvType      string // method receiver type, "" unless a Go method (e.g. "Saga")
	StartByte     uint
	EndByte       uint
	StartLine     uint // 1-based, first line of the full span (attributes/decorators included)
	EndLine       uint // 1-based
	// NameByte/NameLine locate the declared identifier itself. A C# attribute or
	// TS decorator is part of the declaration node, so StartLine points at the
	// attribute line — but "where is this symbol" questions (outline, query,
	// search) want the line that names it.
	NameByte uint
	NameLine uint // 1-based
	BodyHash string
}

// Edge is a reference (call/import/extends/implements) anchored at a byte offset
// so the graph engine can attribute it to its enclosing definition.
type Edge struct {
	Kind      string // calls | imports | extends | implements | references
	DstName   string
	Recv      string // receiver expression text for a member/selector call, else ""
	StartByte uint
	Line      uint // 1-based
}

// TypeBinding records that, at a byte offset, identifier Name has static type
// TypeName. The indexer turns StartByte into a scope (the enclosing definition).
type TypeBinding struct {
	Name      string
	TypeName  string
	StartByte uint
}

// Result is the extracted graph for one file.
type Result struct {
	Symbols  []Symbol
	Edges    []Edge
	Bindings []TypeBinding
}

// countNamedChildrenOfKind counts p's named children of one kind. Comments are
// named nodes in the Go grammar, so a bare NamedChildCount over a grouped
// `type ( … )` block would miscount; filtering by kind is exact.
func widenDefinition(lang, defKind, name string, defNode *sitter.Node, sb, eb, sl, el uint, py *pyFile) (string, uint, uint, uint, uint, []*sitter.Node) {
	var hashNodes []*sitter.Node
	if defNode != nil {
		hashNodes = []*sitter.Node{defNode}
	}
	// A Go type capture is the type_spec, whose span starts at the identifier —
	// the `type` keyword lives on the parent type_declaration. Widen single-spec
	// declarations to the parent so the snippet is byte-exact source; grouped
	// `type ( A …; B … )` blocks keep per-spec spans so each name stays a
	// distinct location.
	if lang == "go" && defKind == "type" && defNode != nil {
		if p := defNode.Parent(); p != nil && p.Kind() == "type_declaration" &&
			countNamedChildrenOfKind(p, "type_spec") == 1 {
			sb, eb = p.StartByte(), p.EndByte()
			sl, el = p.StartPosition().Row+1, p.EndPosition().Row+1
			hashNodes = []*sitter.Node{p}
		}
	}
	// Rust attributes (#[derive(..)], #[test]) precede their item as
	// siblings rather than nesting in it like a C# attribute list. Widen the
	// span over them so snippets show them and annotation edges land on the
	// item; comments between attribute and item are stepped over.
	if lang == "rust" && defNode != nil {
		var attrs []*sitter.Node
		for p := defNode.PrevNamedSibling(); p != nil; p = p.PrevNamedSibling() {
			if k := p.Kind(); k == "attribute_item" {
				sb, sl = p.StartByte(), p.StartPosition().Row+1
				attrs = append(attrs, p)
			} else if k != "line_comment" && k != "block_comment" {
				break
			}
		}
		if len(attrs) > 0 {
			hashNodes = make([]*sitter.Node, 0, len(attrs)+1)
			for i := len(attrs) - 1; i >= 0; i-- {
				hashNodes = append(hashNodes, attrs[i])
			}
			hashNodes = append(hashNodes, defNode)
		}
	}
	if lang == "python" && defNode != nil {
		// Decorators wrap the def/class in a decorated_definition instead of
		// nesting in it; widen the span over them for the same reason as Rust's.
		if p := defNode.Parent(); p != nil && p.Kind() == "decorated_definition" {
			sb, sl = p.StartByte(), p.StartPosition().Row+1
			hashNodes = []*sitter.Node{p}
		}
		if defKind == "function" && pyMethodClass(defNode) != nil {
			defKind = "method"
		}
		if defKind == "class" { // a base named after it means this class, once its statement ran
			py.names[name] = append(py.names[name], pyBinding{scope: pyBindScope(defNode), at: defNode.EndByte(), class: true})
		}
	}
	return defKind, sb, eb, sl, el, hashNodes
}

func countNamedChildrenOfKind(p *sitter.Node, kind string) int {
	n := 0
	for i := uint(0); i < p.NamedChildCount(); i++ {
		if c := p.NamedChild(i); c != nil && c.Kind() == kind {
			n++
		}
	}
	return n
}

// edgeKind maps a reference.* capture suffix to a graph edge kind.
func edgeKind(suffix string) string {
	switch suffix {
	case "call":
		return "calls"
	case "import":
		return "imports"
	case "extends":
		return "extends"
	case "implements":
		return "implements"
	case "annotation":
		return "annotates"
	default:
		return "references"
	}
}

// macroCalls returns the calls written in a Rust macro's argument token tree
// (tree-sitter-rust leaves macro arguments unparsed) and in the trees nested one
// level in it. An identifier is a call when a parenthesized tree follows it
// directly or after a `::<..>` turbofish — `x, (1, 2)`, `vec![..]` and `a::b` are
// not calls — and a `recv.` or `Path::` prefix becomes the receiver, as for calls
// outside macros. Each tree's tokens are read once through cur and every `<` is
// matched to its closer in one stack pass, so the scan stays linear in the size
// of the macro however its angle brackets nest (an unbalanced `a::<a::<…` run
// must not rescan the rest of the tree per identifier).
func macroCalls(args sitter.Node, cur *sitter.TreeCursor, src []byte, nested bool) []Edge {
	toks := args.Children(cur)
	// closer: index of a `<` -> index of the token closing it, or -1 when it
	// closes inside a fused `>>` (in `a::<b::<T>>()` only the outer `a` is followed
	// by the call's arguments).
	closer := map[int]int{}
	var open []int
	pop := func(at int) {
		if len(open) > 0 {
			closer[open[len(open)-1]] = at
			open = open[:len(open)-1]
		}
	}
	for i := range toks {
		switch toks[i].Kind() {
		case "<":
			open = append(open, i)
		case ">":
			pop(i)
		case ">>": // the lexer fuses two closers into one token
			pop(-1)
			pop(i)
		}
	}
	var out []Edge
	for i := range toks {
		tok := toks[i]
		if tok.Kind() == "token_tree" && !nested {
			out = append(out, macroCalls(tok, cur, src, true)...)
			continue
		}
		if tok.Kind() != "identifier" {
			continue
		}
		next := i + 1
		if next+1 < len(toks) && toks[next].Kind() == "::" && toks[next+1].Kind() == "<" {
			c, ok := closer[next+1]
			if !ok || c < 0 {
				continue // unclosed, or closed inside a `>>`
			}
			next = c + 1
		}
		if next >= len(toks) || toks[next].Kind() != "token_tree" {
			continue
		}
		if open := toks[next].Child(0); open == nil || open.Kind() != "(" {
			continue
		}
		recv := ""
		if i >= 2 {
			sep, r := toks[i-1].Kind(), toks[i-2]
			if (sep == "." || sep == "::") && (r.Kind() == "identifier" || (sep == "." && r.Kind() == "self")) {
				recv = r.Utf8Text(src)
			}
		}
		out = append(out, Edge{
			Kind: "calls", DstName: tok.Utf8Text(src), Recv: recv,
			StartByte: tok.StartByte(), Line: tok.StartPosition().Row + 1,
		})
	}
	return out
}

// ParseFile parses src as lang and extracts symbols/edges using the language's
// compiled query. All C-allocating objects are closed before returning. path is
// currently unused but retained for future qualified-name construction.
func (r *Registry) ParseFile(lang, path string, src []byte) (Result, error) {
	l, ok := r.langs[lang]
	if !ok {
		return Result{}, fmt.Errorf("parse: unsupported language %q", lang)
	}
	q, err := r.query(lang)
	if err != nil {
		return Result{}, err
	}

	p := sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(l); err != nil {
		return Result{}, fmt.Errorf("parse: set %s language: %w", lang, err)
	}
	tree := p.Parse(src, nil)
	if tree == nil {
		return Result{}, fmt.Errorf("parse: tree-sitter returned nil tree for %s", lang)
	}
	defer tree.Close()

	cur := sitter.NewQueryCursor()
	defer cur.Close()
	walker := tree.Walk() // reused by macroCalls
	defer walker.Close()

	captureNames := q.CaptureNames()
	var res Result
	py := pyFile{names: map[string][]pyBinding{}, types: map[pyName]string{}}
	matches := cur.Matches(q, tree.RootNode(), src)
	for m := matches.Next(); m != nil; m = matches.Next() {
		var name, recv, recvType, recvName, bindName, bindType string
		var bindAttr, bindFrom, importFrom, importAlias string
		var defKind, refKind string
		var sb, eb, sl, el uint
		var nameByte, nameLine uint
		var recvNameByte, bindByte, selfByte, bindClass uint
		var bindDef uintptr
		var isSelf, onLiteral, isImportFrom bool
		var defNode *sitter.Node
		var refNode sitter.Node
		for _, c := range m.Captures {
			cn := captureNames[c.Index]
			switch {
			case cn == "name":
				name = strings.Trim(c.Node.Utf8Text(src), `"`)
				nameByte = c.Node.StartByte()
				nameLine = c.Node.StartPosition().Row + 1
			case cn == "recv":
				recv = c.Node.Utf8Text(src)
				if lang == "python" {
					onLiteral = pyLiterals[c.Node.Kind()]
					recv = pyRecv(c.Node, src, recv)
				}
			case cn == "recv.type":
				recvType = strings.TrimPrefix(c.Node.Utf8Text(src), "*")
			case cn == "recv.name":
				recvName = c.Node.Utf8Text(src)
				recvNameByte = c.Node.StartByte()
			case cn == "bind.name":
				bindName = c.Node.Utf8Text(src)
				bindByte = c.Node.StartByte()
				if lang == "python" {
					// A `x: T` / `x = T()` in a class body, outside any def, is what
					// methods read as self.x.
					if bindClass, bindDef = pyScope(&c.Node); bindClass != 0 && bindDef == 0 {
						bindAttr, bindName = bindName, ""
					}
				}
			case cn == "bind.attr":
				bindAttr = c.Node.Utf8Text(src)
				bindClass, bindDef = pyScope(&c.Node)
			case cn == "bind.from":
				bindFrom = c.Node.Utf8Text(src)
			case cn == "bind.type":
				bindType = strings.TrimPrefix(c.Node.Utf8Text(src), "*")
			case cn == "bind.self":
				isSelf, selfByte = true, c.Node.StartByte()
			case cn == "bind.recv": // Python self/cls: the class of the def it opens
				def := c.Node.Parent()
				for def != nil && def.Kind() != "function_definition" {
					def = def.Parent()
				}
				if cls := pyMethodClass(def); cls != nil {
					if nm := cls.ChildByFieldName("name"); nm != nil {
						bindName, bindByte, bindType = c.Node.Utf8Text(src), c.Node.StartByte(), nm.Utf8Text(src)
						bindClass, bindDef = pyScope(&c.Node)
					}
				}
			case cn == "import.from":
				importFrom, isImportFrom = c.Node.Utf8Text(src), true
			case cn == "import.alias":
				importAlias = c.Node.Utf8Text(src)
			case cn == "macro.args":
				res.Edges = append(res.Edges, macroCalls(c.Node, walker, src, false)...)
			case strings.HasPrefix(cn, "definition."):
				defKind = strings.TrimPrefix(cn, "definition.")
				n := c.Node
				defNode = &n
				sb, eb = c.Node.StartByte(), c.Node.EndByte()
				sl, el = c.Node.StartPosition().Row+1, c.Node.EndPosition().Row+1
			case strings.HasPrefix(cn, "reference."):
				refKind = strings.TrimPrefix(cn, "reference.")
				refNode = c.Node
				sb = c.Node.StartByte()
				sl = c.Node.StartPosition().Row + 1
			}
		}
		switch {
		case defKind != "" && name != "":
			var hashNodes []*sitter.Node
			defKind, sb, eb, sl, el, hashNodes = widenDefinition(lang, defKind, name, defNode, sb, eb, sl, el, &py)
			res.Symbols = append(res.Symbols, Symbol{
				Kind: defKind, Name: name, QualifiedName: name, RecvType: recvType,
				StartByte: sb, EndByte: eb, StartLine: sl, EndLine: el,
				NameByte: nameByte, NameLine: nameLine,
				BodyHash: hashSymbolNodes(lang, hashNodes, src),
			})
			if recvType != "" && recvName != "" {
				res.Bindings = append(res.Bindings,
					TypeBinding{Name: recvName, TypeName: recvType, StartByte: recvNameByte})
			}
		case refKind != "" && name != "" && !onLiteral:
			if lang == "python" {
				switch refKind {
				case "import":
					recv = py.addImport(path, name, importFrom, importAlias, isImportFrom, pyBindScope(&refNode), sb)
				case "extends":
					cls := refNode.Parent()
					for cls != nil && cls.Kind() != "class_definition" {
						cls = cls.Parent()
					}
					if cls != nil {
						scopes, defBody := pyLookupScopes(cls)
						py.bases = append(py.bases, pyBase{edge: len(res.Edges), qualifier: pyBaseQualifier(refNode, src),
							at: cls.StartByte(), scopes: scopes, defBody: defBody})
					}
				}
			}
			res.Edges = append(res.Edges, Edge{
				Kind: edgeKind(refKind), DstName: name, Recv: recv, StartByte: sb, Line: sl,
			})
		case isSelf && bindType != "":
			// Rust impl/trait body: `self` and `Self` both denote the implementing
			// type, scoped (via the enclosing impl/trait symbol) to the whole body.
			res.Bindings = append(res.Bindings,
				TypeBinding{Name: "self", TypeName: bindType, StartByte: selfByte},
				TypeBinding{Name: "Self", TypeName: bindType, StartByte: selfByte})
		case bindAttr != "" && (bindType != "" || bindFrom != "") && bindClass != 0:
			py.attrs = append(py.attrs, pyAttr{name: bindAttr, typ: bindType, from: bindFrom, class: bindClass, def: bindDef})
		case bindName != "" && bindType != "" && bindType != "var":
			// C# `var x = …` yields an implicit_type "var"; skip it — the real type
			// comes from the object-creation binding pattern. ("var" is a contextual
			// keyword in C# and not a valid type name in Go either, so this is safe.)
			res.Bindings = append(res.Bindings,
				TypeBinding{Name: bindName, TypeName: bindType, StartByte: bindByte})
			if lang == "python" {
				py.types[pyName{bindDef, bindName}] = bindType
			}
		}
	}
	if lang == "python" {
		py.finish(&res)
	}
	return res, nil
}

// pyFile collects what the Python passes need from every match: what imports and
// class statements bind each name, and each def's parameter and local types, for
// the bases and self.x bindings found along the way.
type pyFile struct {
	names map[string][]pyBinding
	types map[pyName]string
	bases []pyBase
	attrs []pyAttr
}

// pyBinding is what binds a name in a scope (the def or class whose body holds
// the statement, 0 for the module) from byte at on: `from M import X [as name]`
// (module M, name X), `import a.b [as name]` (module a.b, or a), or a class
// statement of the file.
type pyBinding struct {
	scope        uintptr
	at           uint
	module, name string
	class        bool
}

// pyBase is an extends edge, what qualifies its base ("m" for m.Base), and where
// its class statement reads that name: at byte at, in scopes (see
// pyLookupScopes), the first of them a def's body when defBody.
type pyBase struct {
	edge      int
	qualifier string
	at        uint
	scopes    []uintptr
	defBody   bool
}

// pyName is a name bound in a def (identified by its node id; 0 is module level).
type pyName struct {
	def  uintptr
	name string
}

// pyAttr is a self.x binding of a class (its name byte), typed by a type
// expression (typ) or by the def's parameter or local it is assigned (from).
type pyAttr struct {
	name, typ, from string
	class           uint
	def             uintptr
}

// addImport records the name an import binds in scope from byte at on, and
// returns the module a from-import reads (a relative one resolved against
// path's package), which the edge carries so it resolves to that module's X
// rather than any X.
func (py *pyFile) addImport(path, name, from, alias string, isFrom bool, scope uintptr, at uint) string {
	b := pyBinding{scope: scope, at: at}
	if !isFrom { // import a.b [as m]: m, or else a, is a module
		if alias == "" {
			name, _, _ = strings.Cut(name, ".")
			alias = name
		}
		b.module = name
		py.names[alias] = append(py.names[alias], b)
		return ""
	}
	b.module, b.name = pyModule(path, from), name
	if alias == "" {
		alias = name
	}
	py.names[alias] = append(py.names[alias], b)
	return b.module
}

// lookup returns what name denotes in base b's class statement, as Python
// finds it: the innermost of b's scopes that binds it, by its last binding
// before the statement — or by its last binding at all in a scope that reaches
// the statement through a def, which runs once that scope has.
func (py *pyFile) lookup(name string, b pyBase) (pyBinding, bool) {
	for i, s := range b.scopes {
		late := i >= 2 || (i == 1 && b.defBody)
		var best pyBinding
		found := false
		for _, d := range py.names[name] {
			if d.scope == s && (late || d.at < b.at) && (!found || d.at > best.at) {
				best, found = d, true
			}
		}
		if found {
			return best, true
		}
	}
	return pyBinding{}, false
}

// finish names each base after the class it denotes — an imported alias's real
// name, with the module the class comes from — and adds the self.x bindings,
// anchored at the class name so their scope is the whole class.
func (py *pyFile) finish(res *Result) {
	for _, b := range py.bases {
		e := &res.Edges[b.edge]
		if b.qualifier == "" { // `class C(Base)`: Base may be imported, maybe as an alias
			if imp, ok := py.lookup(e.DstName, b); ok && imp.name != "" {
				e.DstName, e.Recv = imp.name, imp.module
			}
			continue
		}
		// `class C(m.Base)`: m is an imported module, or a from-imported submodule
		first, rest, dotted := strings.Cut(b.qualifier, ".")
		imp, ok := py.lookup(first, b)
		if !ok || imp.class {
			continue
		}
		module := imp.module
		if imp.name != "" {
			module = strings.TrimPrefix(imp.module+"."+imp.name, ".")
		}
		if module != "" && dotted {
			module += "." + rest
		}
		e.Recv = module
	}
	for _, a := range py.attrs {
		typ := a.typ
		if a.from != "" {
			typ = py.types[pyName{a.def, a.from}]
		}
		if typ != "" {
			res.Bindings = append(res.Bindings, TypeBinding{Name: "self." + a.name, TypeName: typ, StartByte: a.class})
		}
	}
}

// pyModule returns the absolute module a from-import reads: a relative one (.m,
// ..m) is resolved against the package of the importing file at path.
func pyModule(path, from string) string {
	rel := strings.TrimLeft(from, ".")
	level := len(from) - len(rel)
	if level == 0 {
		return from
	}
	pkg := strings.Split(path, "/")
	pkg = pkg[:len(pkg)-1] // the file's directory is its package
	pkg = pkg[:max(0, len(pkg)-(level-1))]
	if rel != "" {
		pkg = append(pkg, rel)
	}
	return strings.Join(pkg, ".")
}

// pyBaseQualifier returns what qualifies a base class expression: "m" for
// m.Base, "a.b" for a.b.Base[T], "" for a bare Base.
func pyBaseQualifier(n sitter.Node, src []byte) string {
	if n.Kind() == "subscript" {
		if v := n.ChildByFieldName("value"); v != nil {
			n = *v
		}
	}
	if n.Kind() == "attribute" {
		if o := n.ChildByFieldName("object"); o != nil {
			return o.Utf8Text(src)
		}
	}
	return ""
}

// pyBindScope returns the scope n's statement binds names in: the node id of the
// def or class whose body holds it, 0 for the module.
func pyBindScope(n *sitter.Node) uintptr {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if k := p.Kind(); k == "function_definition" || k == "class_definition" {
			return p.Id()
		}
	}
	return 0
}

// pyLookupScopes returns the scopes a name in n's statement is looked up in,
// innermost first: n's own (pyBindScope), the defs around it — a class body is no
// scope for what nests in it — and the module, 0. defBody reports whether the
// first is a def.
func pyLookupScopes(n *sitter.Node) (scopes []uintptr, defBody bool) {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "function_definition":
			defBody = defBody || len(scopes) == 0
			scopes = append(scopes, p.Id())
		case "class_definition":
			if len(scopes) == 0 {
				scopes = append(scopes, p.Id())
			}
		}
	}
	return append(scopes, 0), defBody
}

// pyScope returns the name byte of n's innermost enclosing class and the node id
// of its innermost def within that class (0 when there is none).
func pyScope(n *sitter.Node) (class uint, def uintptr) {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "class_definition":
			if nm := p.ChildByFieldName("name"); nm != nil {
				return nm.StartByte(), def
			}
		case "function_definition":
			if def == 0 {
				def = p.Id()
			}
		}
	}
	return 0, def
}

// pyMethodClass returns the class a def is a method of: its nearest enclosing
// def or class, when that is a class. Nil for a function, or a nil def.
func pyMethodClass(def *sitter.Node) *sitter.Node {
	if def == nil {
		return nil
	}
	for p := def.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "class_definition":
			return p
		case "function_definition":
			return nil
		}
	}
	return nil
}

// pyLiterals are the receiver kinds whose methods are the builtins' (", ".join,
// [].append): a call on one gets no edge, which name matching would otherwise
// bind to any same-named method of the worktree.
var pyLiterals = map[string]bool{
	"string": true, "concatenated_string": true, "integer": true, "float": true,
	"list": true, "dictionary": true, "set": true, "tuple": true,
	"list_comprehension": true, "dictionary_comprehension": true, "set_comprehension": true,
}

// pyRecv normalizes a Python call receiver: super() and super(C, self) become
// "super()", which the resolver binds through the enclosing class's bases, and
// m.Type (a CapWords last segment is a class, by PEP 8) becomes Type, the
// receiver static resolution binds, as for Rust's module::Type::f().
func pyRecv(n sitter.Node, src []byte, text string) string {
	switch n.Kind() {
	case "call":
		if f := n.ChildByFieldName("function"); f != nil && f.Kind() == "identifier" && f.Utf8Text(src) == "super" {
			return "super()"
		}
	case "attribute":
		if a := n.ChildByFieldName("attribute"); a != nil {
			if name := a.Utf8Text(src); name != "" && unicode.IsUpper(rune(name[0])) {
				return name
			}
		}
	}
	return text
}
