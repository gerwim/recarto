package grammar

import (
	"bytes"
	"regexp"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Rust's standard library uses conditional const bounds, const traits,
// impls and closures. With the current grammar, one such modifier can
// turn a whole file into an ERROR, hiding even earlier methods.
var rustConstModifier = regexp.MustCompile(`\[\s*const\s*\]|\bconst\s+((unsafe\s+)?(impl|trait)\b|(move\s+)?\|)`)

// Rust also permits a separate visibility for trait implementations,
// e.g. pub impl(self) trait T. Without impl this parses as pub(self).
var rustImplVisibility = regexp.MustCompile(`\bpub\s+(impl)\s*\([\w:\s#]+\)\s+(?:const\s+)?(?:unsafe\s+)?trait\b`)

func recoverRust(best *sitter.Tree, src []byte, ranges []sitter.Range) *sitter.Tree {
	// Each damaged region can disguise later syntax as part of a literal.
	// Only retry when new modifiers are exposed, with a hard cap on
	// malformed input. Most files need at most one retry.
	const maxPasses = 4
	masked := maskRustModifiers(best.RootNode(), src)
	for pass := 0; pass < maxPasses && masked != nil; pass++ {
		retry, err := parse("rust", masked, ranges)
		if err != nil {
			break
		}
		if !retry.RootNode().HasError() {
			best.Close()
			return retry
		}
		if pass+1 < maxPasses {
			masked = maskRustModifiers(retry.RootNode(), masked)
		}
		if syntaxDamage(retry) < syntaxDamage(best) {
			best, retry = retry, best
		}
		retry.Close()
	}
	return best
}

func maskRustModifiers(root *sitter.Node, src []byte) []byte {
	masked := maskRustMacros(root, src)
	if bytes.Contains(src, []byte("pub")) && bytes.Contains(src, []byte("trait")) {
		for _, sub := range rustImplVisibility.FindAllSubmatchIndex(src, -1) {
			if rustCodeAt(root, uint(sub[2]), uint(sub[3])) {
				if masked == nil {
					masked = bytes.Clone(src)
				}
				copy(masked[sub[2]:], "/**/")
			}
		}
	}
	if !bytes.Contains(src, []byte("const")) {
		return masked
	}
	for _, loc := range rustConstModifier.FindAllIndex(src, -1) {
		start, end := loc[0], loc[1]
		if start > 0 && src[start-1] == '#' {
			continue
		}
		if src[start] != '[' {
			end = start + len("const")
		}
		if !rustCodeAt(root, uint(start), uint(end)) {
			continue
		}
		if masked == nil {
			masked = bytes.Clone(src)
		}
		// Make only the unsupported modifier a block comment. All
		// offsets and line breaks stay intact. The extra syntax node
		// retains its original span for snippets and change tracking.
		if src[start] == '[' {
			masked[start], masked[end-1] = ' ', ' '
			start += bytes.Index(src[start:end], []byte("const"))
		}
		copy(masked[start:], "/*c*/")
	}
	return masked
}

func rustCodeAt(root *sitter.Node, start, end uint) bool {
	for n := root.DescendantForByteRange(start, end); n != nil; n = n.Parent() {
		kind := n.Kind()
		switch kind {
		case "identifier", "type_identifier":
			if n.StartByte() < start || n.EndByte() > end {
				return false
			}
		case "line_comment", "block_comment", "token_tree", "macro_definition", "macro_invocation", "attribute_item", "inner_attribute_item":
			return false
		}
		if strings.HasSuffix(kind, "_literal") {
			return false
		}
	}
	return true
}

// Count each damaged span once, even if it contains nested error nodes.
// A missing token has no width but still costs one unit.
func syntaxDamage(tree *sitter.Tree) uint {
	c := tree.Walk()
	defer c.Close()
	var cost uint
	for {
		n := c.Node()
		if n.IsError() || n.IsMissing() {
			cost += max(1, n.EndByte()-n.StartByte())
		} else if n.HasError() && c.GotoFirstChild() {
			continue
		}
		for !c.GotoNextSibling() {
			if !c.GotoParent() {
				return cost
			}
		}
	}
}
