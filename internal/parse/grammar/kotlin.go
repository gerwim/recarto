package grammar

import (
	"bytes"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Kotlin permits the last member and its closing brace on the same line.
// The 1.1 scanner can instead consume the rest of the file into one ERROR,
// especially inside companion objects. Retry with an explicit separator in
// existing horizontal whitespace after a parsed member. Only visit broken
// subtrees and leave literals, comments, byte offsets and line numbers intact.
func recoverKotlin(original *sitter.Tree, src []byte, ranges []sitter.Range) (*sitter.Tree, error) {
	// Fixing a swallowed class may reveal a second missing separator in
	// a later member. Bound retries on genuinely unfinished code. Accept
	// only a complete parse, otherwise keep the original recovery tree.
	tree := original
	for range 2 {
		separated := kotlinMemberSeparators(tree, src)
		if tree != original {
			tree.Close()
		}
		if separated == nil {
			return original, nil
		}
		retry, err := parse("kotlin", separated, ranges)
		if err != nil {
			original.Close()
			return nil, err
		}
		if !retry.RootNode().HasError() {
			original.Close()
			return retry, nil
		}
		tree, src = retry, separated
	}
	tree.Close()
	return original, nil
}

func kotlinMemberSeparators(tree *sitter.Tree, src []byte) []byte {
	var retry []byte
	c := tree.Walk()
	defer c.Close()
	for {
		n := c.Node()
		if n.HasError() && c.GotoFirstChild() {
			continue
		}
		switch n.Kind() {
		case "function_declaration", "property_declaration":
			end := n.EndByte()
			i := end
			for i < uint(len(src)) && (src[i] == ' ' || src[i] == '\t') {
				i++
			}
			if i > end && i < uint(len(src)) && src[i] == '}' {
				if retry == nil {
					retry = bytes.Clone(src)
				}
				retry[i-1] = ';'
			}
		}
		for !c.GotoNextSibling() {
			if !c.GotoParent() {
				return retry
			}
		}
	}
}
