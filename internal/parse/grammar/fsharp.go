package grammar

import (
	"bytes"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// An inline comment after the "=" in a type header can terminate the
// declaration early. The grammar accepts the following members as unrelated
// expressions without reporting a syntax error. Blank only comments the
// parser found in empty type headers, keeping byte offsets, lines and all
// literals intact. Other comments are left in the tree.
func fsharpTypeComments(tree *sitter.Tree, src []byte) []byte {
	var masked []byte
	c := tree.Walk()
	defer c.Close()
	for {
		n := c.Node()
		if n.Kind() == "anon_type_defn" && n.ChildByFieldName("block") == nil && n.NamedChildCount() > 0 {
			last := n.NamedChild(n.NamedChildCount() - 1)
			if last.Kind() == "line_comment" {
				if masked == nil {
					masked = bytes.Clone(src)
				}
				for i := last.StartByte(); i < last.EndByte(); i++ {
					masked[i] = ' '
				}
			}
		}
		// Only declarations and the containers that can hold them matter.
		switch n.Kind() {
		case "file", "namespace", "named_module", "module_defn", "type_definition":
			if c.GotoFirstChild() {
				continue
			}
		}
		for !c.GotoNextSibling() {
			if !c.GotoParent() {
				return masked
			}
		}
	}
}
