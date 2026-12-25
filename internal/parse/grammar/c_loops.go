package grammar

import (
	"bytes"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// A file without a possible do block needs no parser work during
// the one-time refresh. A slash after "do" can introduce a comment.
func possibleDoBlock(src []byte) bool {
	for {
		i := bytes.Index(src, []byte("do"))
		if i < 0 {
			return false
		}
		src = bytes.TrimLeft(src[i+2:], " \t\r\n\v\f")
		if len(src) > 0 && (src[0] == '{' || src[0] == '/' || src[0] == '\\') {
			return true
		}
	}
}

// NeedsLoopRefresh reports whether a parser upgrade could change this
// file. Most C and C++ files can keep their existing graph untouched.
func NeedsLoopRefresh(lang string, src []byte) bool {
	if (lang != "c" && lang != "cpp") || !possibleDoBlock(src) {
		return false
	}
	src = parserBytes(src)
	tree, err := parse(lang, src, nil)
	if err != nil {
		return true
	}
	defer tree.Close()
	return tree.RootNode().HasError() && maskBrokenLoops(tree, src) != nil
}

// A macro in place of "while (...)" can make a C parser absorb every
// following definition into one error. On that error path only, treat
// the block and the macro invocation as two ordinary statements. Keep
// both the macro reference and the original source coordinates.
func recoverLoopMacro(tree *sitter.Tree, lang string, src []byte, ranges []sitter.Range) *sitter.Tree {
	if !tree.RootNode().HasError() || !possibleDoBlock(src) {
		return tree
	}
	masked := maskBrokenLoops(tree, src)
	if masked == nil {
		return tree
	}
	retry, err := parse(lang, masked, ranges)
	if err != nil {
		return tree
	}
	if syntaxDamage(retry) >= syntaxDamage(tree) {
		retry.Close()
		return tree
	}
	tree.Close()
	return retry
}

func maskBrokenLoops(tree *sitter.Tree, src []byte) []byte {
	c := tree.Walk()
	defer c.Close()
	var masked []byte
	for {
		n := c.Node()
		if n.HasError() && c.GotoFirstChild() {
			continue
		}
		if n.Kind() == "do" && n.EndByte()-n.StartByte() == 2 && n.Parent().IsError() && followedByMacro(n) {
			if masked == nil {
				masked = bytes.Clone(src)
			}
			copy(masked[n.StartByte():], "  ")
		}
		for !c.GotoNextSibling() {
			if !c.GotoParent() {
				return masked
			}
		}
	}
}

func skipComments(n *sitter.Node) *sitter.Node {
	for n != nil && n.Kind() == "comment" {
		n = n.NextSibling()
	}
	return n
}

// C and C++ can put both statements under one ERROR, or separate
// the block and the invocation into adjacent errors across a comment.
func followedByMacro(n *sitter.Node) bool {
	outer := skipComments(n.NextSibling())
	if outer == nil {
		return false
	}
	block := outer
	if outer.IsError() {
		block = skipComments(outer.NamedChild(0))
	}
	if block == nil || block.Kind() != "compound_statement" {
		return false
	}
	stmt := skipComments(block.NextNamedSibling())
	if stmt == nil && outer.IsError() {
		stmt = skipComments(outer.NextNamedSibling())
	}
	if stmt != nil && stmt.IsError() {
		stmt = skipComments(stmt.NamedChild(0))
	}
	if stmt == nil || stmt.Kind() != "expression_statement" {
		return false
	}
	call := stmt.NamedChild(0)
	if call == nil || call.Kind() != "call_expression" {
		return false
	}
	target := call.ChildByFieldName("function")
	return target != nil && target.Kind() == "identifier"
}
