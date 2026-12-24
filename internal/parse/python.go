package parse

import (
	"strings"
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// pythonType unwraps annotations with one unambiguous receiver type.
// Optional and Annotated describe their argument, while list[Widget]
// describes a list. A union with two concrete types stays unresolved.
func (f *extraction) pythonType(n *sitter.Node) string {
	for n != nil {
		switch n.Kind() {
		case "type", "parenthesized_expression":
			n = n.NamedChild(0)
		case "identifier":
			return f.pythonTypeName(n)
		case "attribute":
			n = n.ChildByFieldName("attribute")
		case "string":
			return pythonForwardName(unquoteImport(f.text(n)))
		case "binary_operator":
			if !hasChild(n, "|") {
				return ""
			}
			n = otherThanNone(n.ChildByFieldName("left"), n.ChildByFieldName("right"))
		case "generic_type", "subscript":
			name, args := n.NamedChild(0), n.NamedChild(1)
			if name == nil || args == nil {
				return ""
			}
			if name.Kind() == "attribute" {
				name = name.ChildByFieldName("attribute")
			}
			raw := f.text(name)
			if raw != "Optional" && raw != "Annotated" {
				return f.pythonTypeName(name)
			}
			if n.Kind() == "generic_type" {
				if raw == "Optional" && !singleDeclaration(args) {
					return ""
				}
				n = args.NamedChild(0)
			} else {
				if raw == "Optional" && n.NamedChildCount() != 2 {
					return ""
				}
				n = args
			}
		default:
			return ""
		}
	}
	return ""
}

func otherThanNone(left, right *sitter.Node) *sitter.Node {
	if left != nil && left.Kind() == "none" {
		return right
	}
	if right != nil && right.Kind() == "none" {
		return left
	}
	return nil
}

func (f *extraction) pythonTypeName(n *sitter.Node) string {
	name := f.text(n)
	switch name {
	case "Optional", "Annotated", "Union":
		return ""
	}
	return name
}

// Forward references are quoted source. Accept simple dotted names and
// nullable variants, without indexing an arbitrary expression as a type.
func pythonForwardName(s string) string {
	s = strings.TrimSpace(s)
	if a, b, union := strings.Cut(s, "|"); union {
		switch {
		case strings.TrimSpace(a) == "None":
			s = strings.TrimSpace(b)
		case strings.TrimSpace(b) == "None":
			s = strings.TrimSpace(a)
		default:
			return ""
		}
	}
	for part := range strings.SplitSeq(s, ".") {
		if part == "" {
			return ""
		}
		for i, r := range part {
			if r == '_' || unicode.IsLetter(r) || i > 0 && unicode.IsDigit(r) {
				continue
			}
			return ""
		}
	}
	return s[strings.LastIndexByte(s, '.')+1:]
}

// pyFile collects what the Python passes need from every match: what imports and
// class statements bind each name, and each def's parameter and local types, for
// the bases and self.x bindings found along the way.
type pyFile struct {
	module *pyModuleInfo
	names  map[string][]pyBinding
	types  map[pyName]string
	bases  []pyBase
	attrs  []pyAttr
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
	direct       bool // unconditional module-level import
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
func (py *pyFile) addImport(path, name, from, alias string, isFrom bool, node *sitter.Node, at uint) string {
	b := pyBinding{scope: pyBindScope(node), at: at, direct: directPythonImport(node, path, from)}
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
			name := a.Utf8Text(src)
			if startsUpper(name) {
				return name
			}
		}
	}
	return text
}

// A Python docstring is a plain string expression at the start of the
// suite. Use the grammar to locate it before widening a decorated item
// to include its decorators. Never search later statements for quotes.
func (f *extraction) pythonDocstring(n *sitter.Node, s *Symbol) {
	body := n.ChildByFieldName("body")
	if body == nil {
		return
	}
	stmt := body.NamedChild(0)
	if stmt == nil || stmt.Kind() != "expression_statement" || stmt.NamedChildCount() != 1 || stmt.HasError() {
		return
	}
	value := stmt.NamedChild(0)
	for value != nil && value.Kind() == "parenthesized_expression" && value.NamedChildCount() == 1 {
		value = value.NamedChild(0)
	}
	if value == nil {
		return
	}
	if value.Kind() == "concatenated_string" {
		for i, count := uint(0), value.NamedChildCount(); i < count; i++ {
			if !f.pythonTextLiteral(value.NamedChild(i)) {
				return
			}
		}
	} else if !f.pythonTextLiteral(value) {
		return
	}
	s.DocStart, s.DocEnd = value.StartByte(), value.EndByte()
}

func (f *extraction) pythonTextLiteral(n *sitter.Node) bool {
	if n == nil || n.Kind() != "string" {
		return false
	}
	// A byte string or formatted expression is not a docstring.
	raw := f.src[n.StartByte():n.EndByte()]
	if len(raw) > 0 && strings.ContainsRune("ruRU", rune(raw[0])) {
		raw = raw[1:]
	}
	return len(raw) >= 2 && (raw[0] == '\'' || raw[0] == '"')
}

// A Python def in a class body is a method. Decoration wraps the whole
// declaration, including the lines needed to attribute @decorator edges.
func (py *pyFile) declaration(n *sitter.Node, s *Symbol) *sitter.Node {
	if py.module != nil {
		py.module.declaration(n, s)
	}
	if s.Kind == "function" && pyMethodClass(n) != nil {
		s.Kind = "method"
	}
	if s.Kind == "class" {
		py.names[s.Name] = append(py.names[s.Name], pyBinding{scope: pyBindScope(n), at: n.EndByte(), class: true})
	}
	if p := n.Parent(); p != nil && p.Kind() == "decorated_definition" {
		return p
	}
	return n
}

func (f *extraction) pythonReference(m *match, e *Edge) bool {
	if m.receiver != nil {
		if pyLiterals[m.receiver.Kind()] {
			return false
		}
		e.Recv = pyRecv(*m.receiver, f.src, e.Recv)
	}
	switch m.reference {
	case "call":
		if f.py.module != nil && (m.receiver == nil || m.receiver.Kind() == "identifier") {
			f.py.module.calls = append(f.py.module.calls, len(f.Edges))
		}
	case "import":
		e.Recv = f.py.addImport(f.path, e.DstName, f.text(m.from), f.text(m.alias), m.from != nil, m.node, e.StartByte)
	case "extends":
		if cls := ancestor(m.node, "class_definition"); cls != nil {
			scopes, defBody := pyLookupScopes(cls)
			f.py.bases = append(f.py.bases, pyBase{edge: len(f.Edges), qualifier: pyBaseQualifier(*m.node, f.src),
				at: cls.StartByte(), scopes: scopes, defBody: defBody})
		}
	}
	return true
}

func (f *extraction) pythonBinding(m *match, b *TypeBinding) bool {
	if m.typ != nil {
		if m.typ.Kind() == "type" {
			b.TypeName = f.pythonType(m.typ)
			if b.TypeName == "" {
				return false
			}
		} else if !startsUpper(b.TypeName) {
			return false // infer only from a class-shaped callee
		}
	}
	class, def := pyScope(m.binding)
	switch {
	case m.bindingKind == "bind.recv":
		cls := pyMethodClass(ancestor(m.binding, "function_definition"))
		if cls == nil {
			return false
		}
		b.TypeName = f.text(cls.ChildByFieldName("name"))
	case m.bindingKind == "bind.attr" || (class != 0 && def == 0):
		// A class-level assignment and self.x inside a method both bind
		// the attribute for all methods of the class.
		if class != 0 {
			f.py.attrs = append(f.py.attrs, pyAttr{name: b.Name, typ: b.TypeName, from: f.text(m.from), class: class, def: def})
		}
		return false
	}
	// Keep the exact site of each simple annotation or constructor.
	// The leaf of a qualified expression such as other.Reader() cannot
	// be bound by an unrelated "from pkg import Reader".
	if mod := f.py.module; mod != nil && m.typ != nil && f.text(m.typ) == b.TypeName &&
		(m.typ.Kind() == "type" || m.typ.Parent().Kind() == "call") {
		mod.typeSites[b.TypeName] = append(mod.typeSites[b.TypeName], m.typ.StartByte())
	}
	f.py.types[pyName{def, b.Name}] = b.TypeName
	return true
}
