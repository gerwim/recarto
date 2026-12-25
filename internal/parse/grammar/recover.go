package grammar

import (
	"bytes"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// After a parser stalls during error recovery, retry once for known
// unfinished constructs. Trim the temporary text from the syntax tree
// before extracting anything, so every node still points into the file.
func recoverIncomplete(id string, src []byte, cause error) (*sitter.Tree, error) {
	at := len(src)
	var extra []byte
	switch id {
	case "rust":
		// In a broken expression Rust can loop between the closing brace
		// and EOF. Terminate the expression before the final brace.
		trimmed := bytes.TrimRight(src, " \t\r\n")
		if !bytes.HasSuffix(trimmed, []byte("}")) {
			return nil, cause
		}
		at = len(trimmed) - 1
		extra = []byte{';'}
	case "zig":
		// Zig may continue trying different parses at EOF inside a struct.
		depth := bytes.Count(src, []byte("{")) - bytes.Count(src, []byte("}"))
		if depth <= 0 || depth > 64 {
			return nil, cause
		}
		extra = append(extra, '\n') // finish a trailing line comment
		for range depth {
			extra = append(extra, '}')
		}
		extra = append(extra, ';')
	case "objc":
		// An open string in a partial protocol can send the lexer back
		// and forth between the string's contents and EOF.
		if !bytes.ContainsRune(src, '"') {
			return nil, cause
		}
		extra = []byte{'"'}
	default:
		return nil, cause
	}
	padded := make([]byte, 0, len(src)+len(extra))
	padded = append(padded, src[:at]...)
	padded = append(padded, extra...)
	padded = append(padded, src[at:]...)
	tree, err := parse(id, padded, nil)
	if err != nil {
		return nil, err
	}
	start := endPoint(src[:at])
	tree.Edit(&sitter.InputEdit{
		StartByte: uint(at), OldEndByte: uint(at + len(extra)), NewEndByte: uint(at),
		StartPosition: start, OldEndPosition: endPoint(padded[:at+len(extra)]), NewEndPosition: start,
	})
	return tree, nil
}

func endPoint(src []byte) sitter.Point {
	return sitter.Point{
		Row:    uint(bytes.Count(src, []byte("\n"))),
		Column: uint(len(src) - bytes.LastIndexByte(src, '\n') - 1),
	}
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
