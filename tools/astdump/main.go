// Command astdump prints the tree-sitter parse tree of a source file, one node
// per line with byte-accurate field labels. It exists to author and debug the
// .scm extraction queries in internal/parse/queries: run it on a snippet of the
// target language to learn the exact node and field names the grammar emits.
//
//	go run ./tools/astdump file.cs
package main

import (
	"fmt"
	"os"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/gerwim/recarto/internal/parse/grammar"
)

func dump(n *sitter.Node, src []byte, field string, depth int) {
	if !n.IsNamed() {
		return
	}
	label := n.Kind()
	if field != "" {
		label = field + ": " + label
	}
	text := n.Utf8Text(src)
	if nl := strings.IndexByte(text, '\n'); nl >= 0 {
		text = text[:nl] + "…"
	}
	if len(text) > 60 {
		text = text[:60] + "…"
	}
	fmt.Printf("%s%s  %q  [%d-%d]\n", strings.Repeat("  ", depth), label, text, n.StartPosition().Row+1, n.EndPosition().Row+1)
	for i := uint(0); i < n.ChildCount(); i++ {
		dump(n.Child(i), src, n.FieldNameForChild(uint32(i)), depth+1)
	}
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: astdump <file>")
		os.Exit(2)
	}
	src, err := os.ReadFile(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	id, _ := grammar.ForPath(os.Args[1])
	tree, _, err := grammar.Parse(id, os.Args[1], src)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer tree.Close()
	dump(tree.RootNode(), src, "", 0)
}
