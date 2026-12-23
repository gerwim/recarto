package parse

import sitter "github.com/tree-sitter/go-tree-sitter"

// A local function can shadow a member or a top-level function. Python uses
// the enclosing function body, even for defs inside an if. Rust and C# use
// the containing block. C# top-level statements share an implicit Main.
func localScope(lang string, n *sitter.Node) *sitter.Node {
	switch lang {
	case "csharp":
		for p := n.Parent(); p != nil; p = p.Parent() {
			switch p.Kind() {
			case "block", "switch_section", "for_statement", "using_statement", "compilation_unit":
				return p
			}
		}
	case "rust":
		if p := n.Parent(); p != nil && p.Kind() == "block" {
			return p
		}
	case "python":
		if outer := ancestor(n, "function_definition"); outer != nil {
			return outer.ChildByFieldName("body")
		}
	case "javascript", "typescript", "tsx":
		// The body of a TS namespace is also a statement_block, but
		// namespace members are available through a qualified name.
		if block := ancestor(n, "statement_block"); block != nil {
			if owner := block.Parent(); owner != nil && owner.Kind() != "internal_module" && owner.Kind() != "module" {
				return block
			}
		}
	}
	return nil
}

// hasChild checks direct children, including unnamed keywords like static.
func hasChild(n *sitter.Node, kind string) bool {
	for i, k := uint(0), n.ChildCount(); i < k; i++ {
		if n.Child(i).Kind() == kind {
			return true
		}
	}
	return false
}

// Go and JavaScript allow several declarations after a shared keyword.
// Stop at the second declaration to avoid rescanning long groups for each
// member. Comments are extras and do not split a single declaration.
func singleDeclaration(p *sitter.Node) bool {
	one := false
	for i, count := uint(0), p.NamedChildCount(); i < count; i++ {
		if p.NamedChild(i).IsExtra() {
			continue
		}
		if one {
			return false
		}
		one = true
	}
	return one
}

// A local declared with an initializer only shadows the previous binding
// after the initializer. In particular, x in Rust's let x = x.next() still
// refers to the old x. Missing tokens can put the declaration at EOF.
func localBinding(b *TypeBinding, decl, scope *sitter.Node) {
	if scope == nil || scope.EndByte() <= b.StartByte {
		return
	}
	b.ScopeEnd = scope.EndByte()
	if decl.EndByte() < b.ScopeEnd {
		b.StartByte = decl.EndByte()
	}
}

func (f *extraction) scopeLocal(name *sitter.Node, b *TypeBinding) {
	decl := name.Parent()
	if decl == nil {
		return
	}
	switch f.Language {
	case "go":
		localBinding(b, decl, goLocalScope(decl))
	case "rust":
		localBinding(b, decl, localScope("rust", decl))
	case "javascript", "typescript", "tsx":
		localBinding(b, decl, webLocalScope(decl))
	case "csharp":
		if decl.Kind() == "foreach_statement" {
			if body := decl.ChildByFieldName("body"); body != nil {
				b.StartByte, b.ScopeEnd = body.StartByte(), body.EndByte()
			}
			return
		}
		if scope := localScope("csharp", name); scope != nil {
			b.ScopeEnd = f.scopeEnd(scope)
		}
	}
}

func namedChildOfKind(n *sitter.Node, kind string) *sitter.Node {
	for i, k := uint(0), n.NamedChildCount(); i < k; i++ {
		if child := n.NamedChild(i); child.Kind() == kind {
			return child
		}
	}
	return nil
}
