package parse

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/gerwim/recarto/internal/parse/grammar"
)

// A variadic parameter contributes one position to the signature and
// accepts zero or more arguments.
type ParameterList struct {
	Required  int
	Variadic  bool
	Items     []Parameter
	countOnly int // an upper bound when individual parameters are unavailable
}

// Count includes known positions even when we have no names or types.
func (p *ParameterList) Count() int {
	if p.Items == nil {
		return p.countOnly
	}
	return len(p.Items)
}

// Types[0] is the declared type. Each additional entry describes one
// element level in a collection, e.g. List<Row[]> ends with Row.
type Parameter struct {
	Name     string     `json:"name"`
	Types    []TypeName `json:"types,omitempty"`
	Overload string     `json:"overload,omitempty"` // C# preserves primitive types, nullability and array rank here
}

type TypeName struct {
	Name   string `json:"name"`
	Rooted bool   `json:"rooted,omitempty"`
}

// ArgumentUse describes a target-typed creation whose type depends on
// another call. ParentEnd identifies that call in the same source file.
// Keep it separate from named edges until the caller can be identified.
type ArgumentUse struct {
	Creation  Edge
	ParentEnd uint
	Position  int
	Name      string
	Elements  int
}

// ResultUse names the scope where an invocation's return type supplies a
// receiver. ProducerEnd matches the end byte of the earlier call.
type ResultUse struct {
	ProducerEnd         uint
	Name                string
	StartByte, ScopeEnd uint
	Awaited             bool
	Index, Count        int // zero-based slot and expected arity, zero Count means one
}

// Symbol is a definition (function, method, class, …) with its byte/line span.
type Symbol struct {
	Kind                    string
	Name                    string
	QualifiedName           string
	RecvType                string         // declaring type for an out-of-line method (e.g. Go Saga)
	FileScoped              bool           // namespace governs following declarations without containing them
	Private                 bool           // method is private to its declaring type in C#
	Dispatch                string         // e.g. "static", "extension" or "associated"
	ResultType, AwaitedType TypeName       // Go result lists use comma-separated unqualified names
	Parameters              *ParameterList // nil if unknown or not callable
	// Local functions are callable only inside this half-open byte range
	// of the same file. A zero end means ordinary language visibility.
	LocalStart, LocalEnd uint
	StartByte            uint
	EndByte              uint
	StartLine            uint // 1-based, first line of the full span (attributes/decorators included)
	EndLine              uint // 1-based
	// NameByte/NameLine locate the declared identifier itself. A C# attribute or
	// TS decorator is part of the declaration node, so StartLine points at the
	// attribute line — but "where is this symbol" questions (outline, query,
	// search) want the line that names it.
	NameByte uint
	NameLine uint // 1-based
	BodyHash string
	BodyForm BodyForm
	// Optional half-open span of a documentation literal inside the
	// declaration. Source bytes are owned by the indexing caller.
	DocStart, DocEnd uint
}

// Edge is a reference (call/import/extends/implements) anchored at a byte offset
// so the graph engine can attribute it to its enclosing definition.
type Edge struct {
	Member  *MemberAccess // the receiver has the form x.Member
	Kind    string        // calls | imports | extends | implements | references
	DstName string
	// Syntax limits otherwise ambiguous lookups. "new" is explicit
	// construction. Rust distinguishes member calls, paths, macros, derives
	// and negative impls.
	// "type_hint" only limits name-based guesses, never typed dispatch.
	Syntax    string
	Recv      string // a member receiver or a qualified reference prefix
	StartByte uint
	Line      uint // 1-based
	Rooted    bool // a namespace root was explicit, e.g. C# global::
	ArgCount  int  // number of arguments for a call, -1 if unknown
	CallEnd   uint // optional end byte for matching calls to their arguments
}

// MemberAccess keeps the object and member separate, even when the
// source uses null-conditional access or additional parentheses.
type MemberAccess struct{ Receiver, Name string }

// TypeBinding records that, at a byte offset, identifier Name has static type
// TypeName. By default the enclosing definition gives the scope. A nonzero
// ScopeEnd restricts a local binding to [StartByte, ScopeEnd).
type TypeBinding struct {
	Member    bool // member of the containing type, including a positional record property
	Name      string
	TypeName  string
	StartByte uint
	ScopeEnd  uint
	Rooted    bool // lookup starts at the namespace root
}

// ImportedCall identifies a call through a module or package binding.
// Name is the target's name. The edge keeps the spelling at the call site.
type ImportedCall struct {
	Edge           int // index in Result.Edges
	Module         string
	Name           string
	ThroughPackage bool // a package member used as a module, e.g. from p import m; m.f()
}

// ImportedType identifies the source of a Python type name when all
// bindings using that name refer to the same explicit import.
type ImportedType struct {
	Local, Module, Name string
}

// ImportedBase binds a qualified base clause to a relative script.
// Namespace is empty for "import * as x", or the original imported
// name for "import {A as x}". The edge keeps the spelling in the file.
type ImportedBase struct {
	Edge              int
	Module, Namespace string
}

// CallableExport ties a module or package name to a local function or Python class.
type CallableExport struct {
	Symbol    int // index in Result.Symbols
	Name      string
	Uncertain bool // a later wildcard import might replace this declaration
}

// Reexport forwards a named ES module binding. The destination must
// export Target directly before Name can identify a callable.
type Reexport struct {
	Name, Module, Target string
}

// Result is the extracted graph for one file.
type Result struct {
	Language      string // source language, including C++ headers with a .h suffix
	Exports       []CallableExport
	Reexports     []Reexport
	Imported      []ImportedCall
	ImportedBases []ImportedBase
	ImportedTypes []ImportedType
	Package       string   // declared Go package
	PackageNames  []string // competing package declarations, Python attributes or script type exports
	Symbols       []Symbol
	Edges         []Edge
	Bindings      []TypeBinding
	ArgumentTypes map[int][]string // edge index to known argument types by position
	Arguments     []ArgumentUse
	Results       []ResultUse
}

// edgeKind maps a reference.* capture suffix to a graph edge kind.
func edgeKind(suffix string) string {
	switch suffix {
	case "call", "creation":
		return "calls"
	case "import":
		return "imports"
	case "extends":
		return "extends"
	case "implements":
		return "implements"
	case "annotation", "derive":
		return "annotates"
	default:
		return "references"
	}
}

func startsUpper(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

func unquoteImport(s string) string {
	if len(s) >= 2 && s[0] == s[len(s)-1] && strings.ContainsRune("\"'`", rune(s[0])) {
		return s[1 : len(s)-1]
	}
	return s
}

func memberScope(name *sitter.Node) uint {
	for p := name.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "class_declaration", "struct_declaration", "record_declaration", "interface_declaration", "trait_declaration", "class_definition", "mixin_declaration", "extension_declaration":
			return p.StartByte()
		}
	}
	return name.StartByte()
}

// ParseFile parses src as lang and extracts symbols/edges using the language's
// compiled query. path is the slash-separated repo-relative path.
func (r *Registry) ParseFile(lang, path string, src []byte) (Result, error) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.parse(lang, path, src)
}

// The outer ParseFile holds the read lock for the entire file. Embedded
// scripts reuse that lock so a concurrent Close cannot deadlock a nested read.
func (r *Registry) parse(lang, path string, src []byte, ranges ...sitter.Range) (Result, error) {
	tree, dialect, err := grammar.Parse(lang, path, src, ranges...)
	if err != nil {
		return Result{}, err
	}
	defer tree.Close()
	q, err := r.query(dialect)
	if err != nil {
		return Result{}, err
	}

	cur := sitter.NewQueryCursor()
	defer cur.Close()
	// The grammar can disambiguate a header's language. Flow annotations
	// use TSX for syntax recovery but still belong to JavaScript.
	if lang != "javascript" {
		lang = dialect
	}
	f := extraction{Result: Result{Language: lang}, path: path, src: src}
	switch lang {
	case "javascript", "typescript", "tsx":
		if len(ranges) == 0 {
			f.module = webImports(tree.RootNode(), src)
		}
	case "go":
		f.goPkg = &goPackage{declarations: make(map[string]int), hidden: make(map[string]bindingRanges)}
	case "rust":
		f.walker = tree.Walk()
		defer f.walker.Close()
		f.rust = &rustFile{types: make(rustNames), aliases: make(rustNames)}
	case "python":
		f.py = &pyFile{module: pythonModule(tree.RootNode(), path, &f.Result), names: map[string][]pyBinding{}, types: map[pyName]string{}}
	case "php":
		f.phpNamespaces(tree.RootNode())
	}
	names := q.CaptureNames()
	matches := cur.Matches(q, tree.RootNode(), src)
	for m := matches.Next(); m != nil; m = matches.Next() {
		f.extract(names, m.Captures)
	}
	f.hashBodies()
	if f.Language == "java" {
		f.javaImports(tree.RootNode())
	}
	if f.goPkg != nil {
		f.goPkg.finish(path, tree.RootNode(), &f.Result)
	}
	if f.module != nil {
		f.module.finish(&f.Result)
	}
	if f.py != nil {
		f.py.finish(&f.Result)
		if f.py.module != nil {
			f.py.module.finish(&f.Result, f.py.names)
		}
	}
	if f.rust != nil {
		f.rust.finish(tree.RootNode(), &f.Result)
	}
	for _, script := range f.scripts {
		part, err := r.parse(script.lang, path, src, script.span)
		if err != nil {
			return Result{}, err
		}
		f.Symbols = append(f.Symbols, part.Symbols...)
		f.Bindings = append(f.Bindings, part.Bindings...)
		f.Edges = append(f.Edges, part.Edges...)
	}
	return f.Result, nil
}

// An extraction belongs to one ParseFile invocation. Node pointers are only
// borrowed for the current match and never become part of the returned graph.
type extraction struct {
	bodies [][]sitter.Node
	Result
	path          string
	src           []byte
	walker        *sitter.TreeCursor
	py            *pyFile
	php           []phpNamespace
	rust          *rustFile
	module        *webModule
	goPkg         *goPackage
	scripts       []webScript
	aliases       map[string][]csharpAlias
	overloadHints map[string][]TypeBinding
	globalEnd     uint // last C# top-level statement, computed on demand
}

// A query pattern emits a definition, reference or binding. All three are
// assembled after reading every capture: the name can follow the enclosing
// node, and optional captures may be absent.
type match struct {
	definition, reference             string
	node, name, receiver, owner, args *sitter.Node
	binding, typ, self                *sitter.Node
	bindingKind                       string
	from, alias                       *sitter.Node
}

func (f *extraction) extract(names []string, captures []sitter.QueryCapture) {
	var m match
	for i := range captures {
		c := &captures[i]
		n := &c.Node
		key := names[c.Index]
		switch key {
		case "name":
			m.name = n
		case "recv":
			m.receiver = n
		case "recv.type":
			m.owner = n
		case "bind.name", "bind.local", "bind.attr", "bind.this", "bind.member", "bind.recv", "rust.bound", "rust.alias":
			m.binding, m.bindingKind = n, key
		case "bind.type", "type.name":
			m.typ = n
		case "bind.self":
			m.self = n
		case "bind.from", "import.from":
			m.from = n
		case "import.alias":
			m.alias = n
		case "python.binding":
			if f.py.module != nil {
				f.py.module.binding(n, f.src)
			}
		case "web.binding", "web.write":
			if f.module != nil {
				f.module.binding(n, key == "web.write", f.src)
			}
		case "csharp.extern":
			f.addCSharpAlias(n.Parent().Parent(), f.text(n), "", true)
		case "go.package":
			f.Package = f.text(n)
		case "go.binding":
			f.goPkg.binding(n, f.src)
			f.goTypeSwitch(n)
		case "go.values":
			f.Bindings = append(f.Bindings, goValues(n, f.src)...)
			f.goResultBinding(n)
		case "macro.args":
			m.args = n
		case "script":
			if lang := f.scriptLanguage(n); lang != "" {
				f.scripts = append(f.scripts, webScript{lang: lang, span: n.Range()})
			}
		default:
			if kind, ok := strings.CutPrefix(key, "definition."); ok {
				m.definition, m.node = kind, n
			} else if kind, ok := strings.CutPrefix(key, "reference."); ok {
				m.reference, m.node = kind, n
			}
		}
	}
	switch {
	case m.definition != "":
		f.addDefinition(&m)
	case m.reference != "":
		f.addReference(&m)
	case m.binding != nil || m.self != nil:
		f.addBinding(&m)
	}
}

// text is safe for optional captures and incomplete syntax while editing.
func (f *extraction) text(n *sitter.Node) string {
	if n == nil {
		return ""
	}
	return n.Utf8Text(f.src)
}

func (f *extraction) setName(s *Symbol, name *sitter.Node) bool {
	s.Name = f.text(name)
	if s.Name == "" {
		return false
	}
	s.NameByte, s.NameLine = name.StartByte(), name.StartPosition().Row+1
	return true
}

func (f *extraction) addDefinition(m *match) {
	if f.Language == "rust" && m.definition == "impl" {
		m.name = rustType(m.name)
	}
	s := Symbol{Kind: m.definition}
	if !f.setName(&s, m.name) {
		return
	}
	nodes := f.declaration(m, &s)
	if len(nodes) == 0 || s.Name == "" {
		return
	}
	f.emitSymbol(s, nodes)
}

// declaration normalizes the definition kind and returns the syntax to
// include in its snippet and hash. A nil result rejects the match.
func (f *extraction) declaration(m *match, s *Symbol) []*sitter.Node {
	switch f.Language {
	case "erlang":
		return f.erlangDefinition(m, s)
	case "dart":
		return dartDefinition(m.node, s)
	case "rust":
		return f.rustDeclaration(m.node, s)
	case "typescript", "tsx", "javascript":
		return webDeclaration(m.node, s)
	}
	if n := f.declarationNode(m, s); n != nil {
		return []*sitter.Node{n}
	}
	return nil
}

// Most declarations occupy a single syntax node. The cases above also
// include adjacent nodes such as attributes, clauses or a separate body.
func (f *extraction) declarationNode(m *match, s *Symbol) *sitter.Node {
	n := m.node
	switch f.Language {
	case "graphql":
		if s.Kind == "operation" {
			s.Kind = f.text(m.typ)
		}
	case "hcl":
		f.hclDefinition(m, s)
	case "ocaml":
		n = ocamlDefinition(n, s)
	case "proto":
		s.FileScoped = s.Kind == "namespace"
	case "fsharp":
		fsharpDefinition(m, s, f.src)
	case "powershell":
		f.powershellDefinition(n, s)
	case "swift":
		f.swiftDefinition(m, s)
	case "objc":
		n = f.objcDefinition(m, s)
	case "c", "cpp":
		n = f.cDefinition(m, s)
	case "go":
		s.Dispatch = goEmbedding(n, f.src)
		n = goDeclaration(n)
		s.RecvType = goType(m.owner, f.src)
		s.ResultType.Name = goResultType(n, f.src)
		if m.owner != nil {
			f.goPkg.receiver(m.owner, m.node, f.src)
		}
	case "csharp":
		f.csharpDefinition(n, s)
	case "java", "kotlin", "scala":
		f.jvmDefinition(n, s)
	case "php":
		if s.Kind == "namespace" {
			s.FileScoped, s.Name = n.ChildByFieldName("body") == nil, phpName(s.Name)
		}
	case "sql":
		s.Name, s.RecvType = sqlName(s.Name), f.sqlSchema(m.name)
	case "zig":
		zigDefinition(n, s)
	case "julia":
		if !f.juliaDefinition(m, s) {
			return nil
		}
	case "haskell":
		haskellDefinition(n, s)
	case "elixir":
		f.elixirDefinition(n, s)
	case "lua":
		f.luaDefinition(m, s)
	case "r":
		s.Name = unquoteImport(s.Name)
	case "ruby":
		f.rubyDefinition(m, s)
	case "python":
		f.pythonDocstring(n, s)
		n = f.py.declaration(n, s)
	}
	return n
}

// emitSymbol keeps the declaration's location separate from the complete
// source span used by snippets, containment, annotation edges and body hashes.
func (f *extraction) emitSymbol(s Symbol, nodes []*sitter.Node) {
	first, last := nodes[0], nodes[len(nodes)-1]
	if s.Kind == "function" {
		if scope := localScope(f.Language, first); scope != nil {
			s.LocalStart, s.LocalEnd = scope.StartByte(), f.scopeEnd(scope)
			// An error node beyond the last global statement can look
			// like a function outside the implicit Main. It cannot bind.
			if f.Language == "csharp" && s.LocalEnd < last.EndByte() {
				return
			}
		}
	}
	s.QualifiedName = s.Name
	s.StartByte, s.EndByte = first.StartByte(), last.EndByte()
	s.StartLine, s.EndLine = first.StartPosition().Row+1, last.EndPosition().Row+1
	// Query captures are borrowed. Copy the lightweight node handles
	// until the hash pass runs, while the syntax tree is still alive.
	body := make([]sitter.Node, len(nodes))
	for i, n := range nodes {
		body[i] = *n
	}
	f.bodies = append(f.bodies, body)
	switch s.Kind {
	case "function", "method", "constructor":
		s.BodyForm = callableForm(last)
	}
	f.Symbols = append(f.Symbols, s)
}

// Rust attributes and TS method decorators precede the item as siblings.
// Comments can intervene without detaching the attribute from its target.
func withAttributes(n *sitter.Node, kind string) []*sitter.Node {
	var nodes []*sitter.Node
	for p := n.PrevNamedSibling(); p != nil; p = p.PrevNamedSibling() {
		if p.Kind() == kind {
			nodes = append(nodes, p)
		} else if !p.IsExtra() {
			break
		}
	}
	slices.Reverse(nodes)
	return append(nodes, n)
}

// A selector may follow a receiver on a different line. Point at the
// referenced name so navigation and text search agree on the call site.
// Some grammars infer a target from outside the reference (C# target-typed
// new, for example). Keep the expression's own position in that case.
func (m *match) referenceSite() *sitter.Node {
	site := m.name
	if site == nil {
		site = m.typ
	}
	if site == nil || site.StartByte() < m.node.StartByte() || site.EndByte() > m.node.EndByte() {
		return m.node
	}
	return site
}

func (e *Edge) pointAt(site *sitter.Node) {
	if site != nil {
		e.StartByte = site.StartByte()
		e.Line = site.StartPosition().Row + 1
	}
}

func (f *extraction) addReference(m *match) {
	e := Edge{Kind: edgeKind(m.reference), DstName: f.text(m.name), Recv: f.text(m.receiver), ArgCount: -1}
	e.pointAt(m.referenceSite())
	switch m.reference {
	case "creation":
		e.Syntax = "new"
	case "import":
		e.DstName = unquoteImport(e.DstName)
	}
	if f.normalizeReference(m, &e) && e.DstName != "" {
		if f.Language == "csharp" && e.ArgCount > 0 && m.reference == "call" {
			f.recordArgumentTypes(f.csharpArgumentTypes(m, e.ArgCount))
		}
		f.Edges = append(f.Edges, e)
	}
}

// Associate the evidence with the next edge, never with an implicit
// construction that is still waiting for its parent call.
func (f *extraction) recordArgumentTypes(types []string) {
	if len(types) == 0 {
		return
	}
	if f.ArgumentTypes == nil {
		f.ArgumentTypes = make(map[int][]string)
	}
	f.ArgumentTypes[len(f.Edges)] = types
}

// Keep these file-local hints separate from graph receiver bindings.
// In particular, a primitive array can select an overload even though
// it has no corresponding class in the source graph.
func (f *extraction) rememberOverloadHint(hint TypeBinding) {
	if f.overloadHints == nil {
		f.overloadHints = make(map[string][]TypeBinding)
	}
	f.overloadHints[hint.Name] = append(f.overloadHints[hint.Name], hint)
}

func (f *extraction) localArgumentType(name string, arg *sitter.Node, scopeStart uint) string {
	hints := f.overloadHints[name]
	for i := len(hints) - 1; i >= 0; i-- {
		b := hints[i]
		if b.StartByte >= scopeStart && b.StartByte <= arg.StartByte() && arg.EndByte() <= b.ScopeEnd {
			return b.TypeName
		}
	}
	return ""
}

// A match can be part of a more specific construct. For instance, a
// literal require is already represented by an import edge.
func (f *extraction) normalizeReference(m *match, e *Edge) bool {
	switch f.Language {
	case "go":
		if e.Kind == "calls" {
			f.goCall(m, e)
		}
	case "erlang":
		erlangReference(m, e)
	case "graphql":
		e.Syntax = m.reference
		if p := m.node.Parent(); p != nil && p.Kind() == "implements_interfaces" {
			e.Kind = "implements"
			e.Syntax = "interface"
		}
	case "hcl":
		if m.reference == "address" {
			e.DstName = f.hclAddress(m.node, e.DstName)
		}
	case "ocaml":
		ocamlReference(m, e)
	case "proto":
		if m.reference == "type" {
			e.DstName = strings.TrimPrefix(e.DstName, ".")
		}
	case "fsharp":
		fsharpReference(e)
	case "powershell":
		f.powershellReference(m, e)
	case "objc":
		f.objcReference(m, e)
	case "swift":
		f.swiftReference(m, e)
	case "c", "cpp":
		f.cReference(m, e)
	case "typescript", "tsx", "javascript":
		if (e.Kind == "extends" || e.Kind == "implements") && m.receiver != nil {
			e.Syntax = "qualified_type"
			e.Recv = webQualifier(m.receiver, f.src)
		}
		return !isRequireImport(m, e)
	case "php":
		f.phpReference(m, e)
	case "sql":
		f.sqlReference(m, e)
	case "dart":
		f.dartReference(m, e)
	case "haskell":
		e.Recv = strings.TrimSuffix(e.Recv, ".")
	case "julia":
		f.juliaReference(m, e)
	case "elixir":
		return m.reference != "call" || f.elixirCall(m)
	case "bash", "lua", "r":
		f.scriptImport(m, e)
	case "ruby":
		f.rubyReference(m, e)
	case "rust":
		return f.rustReference(m, e)
	case "python":
		return f.pythonReference(m, e)
	case "java", "kotlin", "scala":
		f.jvmReference(m, e)
	case "csharp":
		f.csharpReference(m, e)
	}
	return true
}

func (f *extraction) bindingType(n *sitter.Node) string {
	switch f.Language {
	case "rust":
		return f.rustBindingType(n)
	case "swift":
		return f.text(swiftType(n))
	case "zig":
		return f.zigType(n)
	case "php":
		return f.phpType(n)
	case "ruby":
		return rubyName(f.text(n))
	case "go":
		return goType(n, f.src)
	case "java":
		return f.javaTypeName(n)
	case "kotlin":
		if n != nil && n.Kind() == "nullable_type" {
			n = n.NamedChild(0)
		}
		if n != nil && n.Kind() == "user_type" {
			return f.kotlinPath(n)
		}
		fallthrough
	case "scala":
		return f.text(jvmType(n))
	case "typescript", "tsx":
		return webType(n, f.src)
	default:
		return f.text(n)
	}
}

func (f *extraction) addBinding(m *match) {
	var typ string
	var rooted bool
	if f.Language == "csharp" {
		if f.csharpExternField(m) {
			return
		}
		target := m.typ
		if m.bindingKind == "bind.local" && target != nil && target.Kind() == "implicit_type" {
			target = f.csharpInferredType(m.binding)
		}
		typ, rooted = f.csharpType(target)
	} else {
		typ = f.bindingType(m.typ)
		rooted = f.Language == "php" // phpType already resolved the namespace.
	}
	if m.self != nil {
		// Rust impl/trait: both spellings denote the implementing type.
		if typ != "" {
			f.rust.types.record(m.self.Parent(), "Self", typ)
			for _, name := range []string{"self", "Self"} {
				f.Bindings = append(f.Bindings, TypeBinding{Name: name, TypeName: typ, StartByte: m.self.StartByte()})
			}
		}
		return
	}
	b := TypeBinding{Name: f.text(m.binding), TypeName: typ, Rooted: rooted, StartByte: m.binding.StartByte()}
	if f.Language == "go" && !goParameterScope(m.binding, &b) {
		return
	}
	if f.Language == "java" {
		f.javaBinding(m, &b)
	}
	if f.Language == "kotlin" {
		kotlinBinding(m.binding, &b)
	}
	if f.Language == "swift" {
		b.StartByte = swiftBindingScope(m.binding)
	}
	if f.Language == "cpp" || f.Language == "objc" {
		f.cBinding(m, &b)
	}
	if f.py != nil && !f.pythonBinding(m, &b) {
		return
	}
	switch m.bindingKind {
	case "rust.alias", "rust.bound":
		// In addition to x: T, the type parameter itself can be a
		// receiver, e.g. T::make() in a function with T: Factory.
		if scope := rustScope(m.binding); scope != nil {
			f.rust.types.record(scope, b.Name, typ)
			if m.bindingKind == "rust.alias" {
				f.rust.aliases.record(scope, b.Name, typ)
			}
			b.StartByte, b.ScopeEnd = scope.StartByte(), scope.EndByte()
		}
	case "bind.local":
		f.scopeLocal(m.binding, &b)
	case "bind.this", "bind.member":
		// Members are visible across the entire type, including properties
		// whose own definitions occupy a narrower scope.
		b.StartByte = memberScope(m.binding)
		if m.bindingKind == "bind.this" {
			b.Name = "this." + b.Name
		}
	}
	if f.Language == "csharp" {
		f.csharpOverloadHint(m, b)
	}
	f.recordBinding(m, b)
}

// Validate the final scope and add any alternate spellings for explicit
// member access. A this-qualified alias is never a separate declaration.
func (f *extraction) recordBinding(m *match, b TypeBinding) {
	if b.Name == "" || b.TypeName == "" || (b.TypeName == "var" && (f.Language == "csharp" || f.Language == "java")) {
		return
	}
	if f.Language == "csharp" {
		// Recovery can place a declaration expression after the last
		// top-level statement. An empty scope would otherwise be widened
		// to the enclosing declaration or file by the indexer.
		if b.ScopeEnd > 0 && b.ScopeEnd <= b.StartByte {
			return
		}
		b.Member = m.bindingKind == "bind.member" || csharpRecordProperty(m.binding)
	}
	f.Bindings = append(f.Bindings, b)
	b.Member = false
	if (f.Language == "typescript" || f.Language == "tsx") && parameterProperty(m.binding) {
		b.Name, b.StartByte = "this."+b.Name, memberScope(m.binding)
		f.Bindings = append(f.Bindings, b)
	}
	if f.Language == "csharp" && m.bindingKind == "bind.member" {
		// An explicit this.field bypasses a same-named local or parameter.
		b.Name = "this." + b.Name
		f.Bindings = append(f.Bindings, b)
	}
}

func ancestor(n *sitter.Node, kind string) *sitter.Node {
	for p := n.Parent(); p != nil; p = p.Parent() {
		if p.Kind() == kind {
			return p
		}
	}
	return nil
}
