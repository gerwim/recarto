package parse

import (
	"slices"
	"strings"
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// A genuine block comment always starts with /*. The grammar fallback
// preserves the original byte span of a recovered keyword.
func recoveredRustKeyword(n *sitter.Node, src []byte) string {
	switch n.EndByte() - n.StartByte() {
	case 4, 5:
		if word := n.Utf8Text(src); word == "const" || word == "impl" {
			return word
		}
	}
	return ""
}

// rustType returns the nominal type at the end of a path, or a complete
// structural receiver. A raw pointer, tuple or array is a type in its
// own right. Its methods do not belong to the pointee or element type.
func rustType(n *sitter.Node) *sitter.Node {
	for n != nil {
		switch n.Kind() {
		case "identifier", "type_identifier", "primitive_type", "never_type", "unit_type":
			return n
		case "scoped_identifier", "scoped_type_identifier":
			n = n.ChildByFieldName("name")
		case "generic_type", "generic_type_with_turbofish", "reference_type", "qualified_type":
			n = n.ChildByFieldName("type")
		case "abstract_type", "dynamic_type":
			n = n.ChildByFieldName("trait")
		case "bounded_type", "bracketed_type":
			n = n.NamedChild(0)
		case "tuple_type":
			// A parenthesized trait object, unlike a tuple, has no comma.
			if n.ChildCount() == 3 {
				n = n.NamedChild(0)
				continue
			}
			return rustStructuralType(n)
		case "function_type":
			if trait := n.ChildByFieldName("trait"); trait != nil {
				n = trait
				continue
			}
			return rustStructuralType(n)
		case "pointer_type", "array_type", "macro_invocation":
			return rustStructuralType(n)
		default:
			return nil
		}
	}
	return nil
}

// A type spelling becomes the prefix of every method name. Limit its
// length and exclude arbitrary const expressions from that prefix.
func rustStructuralType(n *sitter.Node) *sitter.Node {
	if n.EndByte()-n.StartByte() > 256 || n.HasError() {
		return nil
	}
	if length := n.ChildByFieldName("length"); length != nil {
		switch length.Kind() {
		case "identifier", "scoped_identifier", "integer_literal":
		default:
			return nil
		}
	}
	return n
}

// Use the same spelling in impls, bindings and qualified calls. Keep
// type punctuation but reject literals, comments and embedded blocks.
// A macro-written type retains its spelling without guessing an expansion.
func rustReceiverName(name string) string {
	if !strings.ContainsAny(name, "[]*()!") {
		return name
	}
	var prev rune
	for _, r := range name {
		if r == '\'' && (unicode.IsLetter(prev) || unicode.IsNumber(prev)) {
			return ""
		}
		if !unicode.IsLetter(r) && !unicode.IsNumber(r) && !unicode.IsMark(r) &&
			!unicode.IsSpace(r) && !strings.ContainsRune("_#[]*()!&':,;<>-", r) {
			return ""
		}
		prev = r
	}
	name = strings.Join(strings.Fields(name), " ")
	return strings.ReplaceAll(name, "::", ".")
}

// An inherent impl can supply members for an unqualified local type.
// A scoped path such as other::Queue loses its qualifier in rustType,
// so check the original syntax here, before names enter the graph.
func rustInherentImpl(n *sitter.Node) bool {
	if n.HasError() || n.ChildByFieldName("trait") != nil {
		return false
	}
	scope := n.Parent()
	if scope != nil && scope.Kind() == "declaration_list" {
		scope = scope.Parent()
	}
	if scope == nil || scope.Kind() != "source_file" && scope.Kind() != "mod_item" {
		return false
	}
	receiver := n.ChildByFieldName("type")
	if receiver != nil && receiver.Kind() == "generic_type" {
		receiver = receiver.ChildByFieldName("type")
	}
	return receiver != nil && receiver.Kind() == "type_identifier" && !receiver.IsMissing()
}

// A Rust associated function has no receiver. It can be named through
// Type::method or Self::method but cannot answer value.method().
func (f *extraction) rustDeclaration(n *sitter.Node, s *Symbol) []*sitter.Node {
	nodes := withAttributes(n, "attribute_item")
	if s.Kind == "impl" {
		s.Name = rustReceiverName(s.Name)
		if rustInherentImpl(n) {
			s.Dispatch = "inherent"
		}
	}
	if s.Kind == "impl" || s.Kind == "trait" {
		// A leading const is a sibling. A modifier after pub is already
		// inside the declaration span and its body hash.
		for prev := n.PrevNamedSibling(); prev != nil && prev.IsExtra(); prev = prev.PrevNamedSibling() {
			if prev.Kind() == "block_comment" && recoveredRustKeyword(prev, f.src) == "const" {
				nodes = slices.Insert(nodes, len(nodes)-1, prev)
				break
			}
		}
	}
	if s.Kind == "method" && !rustHasSelf(n.ChildByFieldName("parameters")) {
		s.Dispatch = "associated"
	}
	if s.Kind != "function" {
		return nodes
	}
	if block := localScope("rust", n); block != nil {
		// A nested function can shadow an import throughout the block.
		f.rust.aliases.record(block, s.Name, s.Name)
	}
	// A procedural macro is written as a function. Its public name for a
	// custom derive comes from the first macro argument, not the function.
	for _, item := range nodes[:len(nodes)-1] {
		attr := item.NamedChild(0)
		if attr == nil {
			continue
		}
		switch f.text(attr.NamedChild(0)) {
		case "proc_macro":
			s.Kind = "macro"
		case "proc_macro_attribute":
			s.Kind, s.Dispatch = "macro", "attribute"
		case "proc_macro_derive":
			if args := attr.ChildByFieldName("arguments"); args != nil {
				if name := args.NamedChild(0); name != nil && name.Kind() == "identifier" {
					f.setName(s, name)
					s.Kind, s.Dispatch = "macro", "derive"
				}
			}
		}
	}
	return nodes
}

func rustHasSelf(params *sitter.Node) bool {
	if params == nil {
		return false
	}
	for i, k := uint(0), params.NamedChildCount(); i < k; i++ {
		p := params.NamedChild(i)
		switch p.Kind() {
		case "self_parameter":
			return true
		case "parameter":
			// Explicit receiver types, e.g. self: Pin<&mut Self>.
			pattern := p.ChildByFieldName("pattern")
			return pattern != nil && pattern.Kind() == "self"
		}
	}
	return false
}

// A recovered macro declaration has a synthetic opening brace. Its first
// identifier (after any visibility scope) is the original macro name.
func rustMacroDefinition(args *sitter.Node, src []byte) *sitter.Node {
	if pos := args.StartByte(); pos >= uint(len(src)) || src[pos] == '(' || src[pos] == '[' || src[pos] == '{' {
		return nil
	}
	for i, count := uint(0), args.NamedChildCount(); i < count; i++ {
		if name := args.NamedChild(i); name.Kind() == "identifier" {
			return name
		}
	}
	return nil
}

// The bang before a trait negates an impl. A bang in the receiver
// (the never type or a macro) has no effect on the relationship.
func negativeRustImpl(n *sitter.Node) bool {
	if n.Kind() != "impl_item" {
		return false
	}
	trait := n.ChildByFieldName("trait")
	if trait == nil {
		return false
	}
	for prev := trait.PrevSibling(); prev != nil; prev = prev.PrevSibling() {
		if !prev.IsExtra() {
			return prev.Kind() == "!"
		}
	}
	return false
}

func (f *extraction) rustReference(m *match, e *Edge) bool {
	switch m.reference {
	case "extends":
		if negativeRustImpl(m.node) {
			e.Kind, e.Syntax = "references", "negative_impl"
		}
	case "macro":
		if name := rustMacroDefinition(m.args, f.src); name != nil {
			// Template contents contribute no calls or references.
			f.addDefinition(&match{definition: "macro", node: m.node, name: name})
			return false
		}
		e.Syntax = "macro"
		f.Edges = append(f.Edges, macroCalls(*m.args, f.walker, f.src)...)
	case "derive":
		e.Syntax = "derive"
	case "call":
		if m.owner != nil {
			e.Recv = rustReceiverName(f.text(rustType(m.owner)))
			e.Syntax = rustPathSyntax(e.Recv)
		} else if m.receiver != nil {
			e.Syntax = "member"
		}
	}
	return true
}

// rustBindingType follows explicit types, struct literals and the conventional
// T::new / T::default constructors. A plain function call gives no type evidence.
func (f *extraction) rustBindingType(n *sitter.Node) string {
	for n != nil && n.Kind() == "reference_expression" {
		n = n.ChildByFieldName("value")
	}
	if n == nil {
		return ""
	}
	switch n.Kind() {
	case "struct_expression":
		n = n.ChildByFieldName("name")
	case "call_expression":
		fn := n.ChildByFieldName("function")
		if fn != nil && fn.Kind() == "generic_function" {
			fn = fn.ChildByFieldName("function")
		}
		if fn == nil || fn.Kind() != "scoped_identifier" {
			return ""
		}
		switch f.text(fn.ChildByFieldName("name")) {
		case "new", "default":
			n = fn.ChildByFieldName("path")
		default:
			return ""
		}
	}
	return rustReceiverName(f.text(rustType(n)))
}

// These macros consume data, syntax or tokens as text. Their contents
// can look like calls even when the macro is itself nested in a token tree.
func quotedRustMacro(name string) bool {
	switch name {
	case "stringify", "quote", "quote_spanned", "cfg", "include_str", "include_bytes":
		return true
	}
	return false
}

// Rust macro arguments are token trees. Walk all nested groups in source
// order without recursing or copying an ever-growing list of results back
// up the stack. Only an identifier immediately followed by (...) or a
// turbofish and (...) is a call. A query anchor would skip punctuation.
func macroCalls(args sitter.Node, cur *sitter.TreeCursor, src []byte) []Edge {
	if p := args.Parent(); p != nil {
		name := rustType(p.ChildByFieldName("macro"))
		if name != nil && quotedRustMacro(name.Utf8Text(src)) {
			return nil
		}
	}
	var out []Edge
	stack := []tokenGroup{newTokenGroup(args, cur)}
	for len(stack) > 0 {
		group := &stack[len(stack)-1]
		if group.pos == len(group.tokens) {
			stack = stack[:len(stack)-1]
			continue
		}
		i := group.pos
		group.pos++
		tok := group.tokens[i]
		switch tok.Kind() {
		case "token_tree":
			if i >= 2 && group.tokens[i-1].Kind() == "!" && quotedRustMacro(group.tokens[i-2].Utf8Text(src)) {
				continue
			}
			if tok.ChildCount() > 2 {
				stack = append(stack, newTokenGroup(tok, cur))
			}
		case "identifier":
			if group.isCall(i) {
				recv := group.receiver(i, src)
				out = append(out, Edge{
					Kind: "calls", DstName: tok.Utf8Text(src), Recv: recv, Syntax: group.syntax(i, recv), ArgCount: -1,
					StartByte: tok.StartByte(), Line: tok.StartPosition().Row + 1,
				})
			}
		}
	}
	return out
}

type tokenGroup struct {
	tokens []sitter.Node
	pos    int
	pairs  map[int]int
}

// Match angle brackets in one stack pass. Unbalanced runs of a::<a::<...
// must not rescan the rest of the tree once per identifier. In a fused >>
// only the outer generic can be followed by arguments or a path separator.
func newTokenGroup(n sitter.Node, cur *sitter.TreeCursor) tokenGroup {
	children := n.Children(cur)
	g := tokenGroup{tokens: children[:0]}
	var open []int
	for _, tok := range children {
		if tok.IsExtra() {
			continue
		}
		i := len(g.tokens)
		g.tokens = append(g.tokens, tok)
		switch tok.Kind() {
		case "<":
			open = append(open, i)
		case ">", ">>":
			if tok.Kind() == ">>" && len(open) > 0 {
				open = open[:len(open)-1]
			}
			if len(open) > 0 {
				if g.pairs == nil {
					g.pairs = make(map[int]int)
				}
				start := open[len(open)-1]
				g.pairs[start], g.pairs[i] = i, start
				open = open[:len(open)-1]
			}
		}
	}
	return g
}

func (g tokenGroup) isCall(i int) bool {
	t := g.tokens
	// A macro may accept items. The name in fn build() is a declaration.
	if i > 0 && t[i-1].Kind() == "fn" {
		return false
	}
	next := i + 1
	if next+1 < len(t) && t[next].Kind() == "::" && t[next+1].Kind() == "<" {
		closer, ok := g.pairs[next+1]
		if !ok {
			return false
		}
		next = closer + 1
	}
	if next >= len(t) || t[next].Kind() != "token_tree" {
		return false
	}
	first := t[next].Child(0)
	return first != nil && first.Kind() == "("
}

// A conventional type name in Arc::new is evidence against an arbitrary
// free function named new. Explicit matches still win, even for an
// uppercase module name.
func rustPathSyntax(receiver string) string {
	if startsUpper(receiver) {
		return "type_hint"
	}
	return "path"
}

func (g tokenGroup) syntax(i int, receiver string) string {
	if i > 0 {
		switch g.tokens[i-1].Kind() {
		case ".":
			return "member"
		case "::":
			return rustPathSyntax(receiver)
		}
	}
	return ""
}

func (g tokenGroup) receiver(i int, src []byte) string {
	t := g.tokens
	if i < 2 {
		return ""
	}
	sep := t[i-1].Kind()
	if sep != "." && sep != "::" {
		return ""
	}
	r := i - 2
	if open, ok := g.pairs[r]; ok && sep == "::" && open < r {
		if open < 2 || t[open-1].Kind() != "::" {
			return g.qualifiedReceiver(open, r, src)
		}
		r = open - 2 // Type::<...>::method()
	}
	if t[r].Kind() == "identifier" || (sep == "." && t[r].Kind() == "self") {
		return t[r].Utf8Text(src)
	}
	return ""
}

// <crate::Type<T> as Trait>::method() uses Type, just like rustType on a
// qualified_type. Only scan the leading path, never the nested type arguments.
func (g tokenGroup) qualifiedReceiver(open, close int, src []byte) string {
	name := ""
	for _, token := range g.tokens[open+1 : close] {
		switch token.Kind() {
		case "identifier":
			name = token.Utf8Text(src)
		case "crate", "self", "super", "::", "&", "mut", "mutable_specifier":
		default:
			return name
		}
	}
	return name
}

type rustFile struct {
	types   rustNames
	aliases rustNames
}

// A use declaration can follow its uses. Resolve after the complete file
// has been visited, respecting the nearest import and the separate scope
// of inline modules. Only unqualified references use the local spelling.
func (r *rustFile) finish(root *sitter.Node, result *Result) {
	if len(r.types) != 0 {
		result.Bindings = r.resolve(root, result.Bindings)
	}
	if len(r.aliases) == 0 {
		return
	}
	for i := range result.Edges {
		e := &result.Edges[i]
		if e.Recv != "" || e.Syntax == "path" || e.Syntax == "member" || e.Kind == "imports" {
			continue
		}
		if aliases := r.aliases.lookup(root, e.DstName, e.StartByte); len(aliases) > 0 {
			e.DstName = aliases[0]
		}
	}
}

// rustNames maps a type name (e.g. T) and its declaring scope to its bounds
// or import target. An AST id is only meaningful within this parse tree.
type rustNames map[string]map[uintptr][]string

func (names rustNames) record(scope *sitter.Node, name, typ string) {
	if scope == nil || name == "" || typ == "" {
		return
	}
	if names[name] == nil {
		names[name] = make(map[uintptr][]string)
	}
	names[name][scope.Id()] = append(names[name][scope.Id()], typ)
}

func rustScope(n *sitter.Node) *sitter.Node {
	for p := n.Parent(); p != nil; p = p.Parent() {
		switch p.Kind() {
		case "type_parameters", "where_clause":
			return p.Parent()
		case "source_file", "declaration_list", "block":
			return p
		}
	}
	return nil
}

func (names rustNames) lookup(root *sitter.Node, name string, at uint) []string {
	scopes := names[name]
	if len(scopes) == 0 {
		return nil
	}
	for n := root.DescendantForByteRange(at, at+1); n != nil; n = n.Parent() {
		if types := scopes[n.Id()]; len(types) > 0 {
			return types
		}
		// A Rust child module needs its own use declaration.
		if n.Kind() == "mod_item" {
			break
		}
	}
	return nil
}

// Substitute only in the innermost matching scope. Each bound can supply
// methods, so T: Read + Write gives the receiver two candidate types.
func (r *rustFile) resolve(root *sitter.Node, bindings []TypeBinding) []TypeBinding {
	out := make([]TypeBinding, 0, len(bindings))
	for _, b := range bindings {
		// A scoped let starts just after the declaration. Look up bounds
		// before the next statement, even when it begins on the same line.
		at := b.StartByte
		if b.ScopeEnd > 0 && at > 0 {
			at--
		}
		types := r.types.lookup(root, b.TypeName, at)
		if len(types) == 0 {
			out = append(out, b)
			continue
		}
		for _, typ := range types {
			// A bound can itself be imported under a different name.
			// Follow one use alias, never recurse through a cyclic import.
			if alias := r.aliases.lookup(root, typ, at); len(alias) > 0 {
				typ = alias[0]
			}
			b.TypeName = typ
			out = append(out, b)
		}
	}
	return out
}
