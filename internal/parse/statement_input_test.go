package parse

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/parse/grammar"
	sitter "github.com/tree-sitter/go-tree-sitter"
)

func TestStatementInput(t *testing.T) {
	for _, tc := range []struct{ lang, code, want string }{
		{"go", "func f(){ limit := read(); if limit > 0 { use() } }", "limit"},
		{"python", "def f():\n    limit = read()\n    while limit:\n        use()\n", "limit"},
		{"rust", "fn f(){ let mut limit = read(); while !limit.done() { work(); } }", "limit"},
		{"kotlin", "fun f() { val limit = read()\n if (limit > 0) use() }", "limit"},
		{"javascript", "function f(){ const limit = read(); if (ok) { work(limit) } }", "limit"},
		{"typescript", "function f(){ const limit: number = read(); if (limit > 0) work() }", "limit"},
		{"c", "int f(){ int limit = read(); if (limit) return 1; }", "limit"},
		{"csharp", "class C { void Run(){ var limit = Read(); if (limit > 0) Work(); } }", "limit"},
		{"java", "class C { void run(){ int limit = read(); if (limit > 0) work(); } }", "limit"},
		{"javascript", "function f(){ const value = read(); if (item.value) work() }", ""},
		{"javascript", "function f(){ item.value = read(); if (value) work() }", ""},
		{"javascript", "function f(){ const value = read(); if (ok) { let value = 2; work(value) } }", ""},
		{"javascript", "function f(){ const value = read(), next = 9; if (value) work() }", ""},
		{"python", "def f():\n    consume(limit=read())\n    if limit:\n        use()\n", ""},
		{"python", "def f():\n    limit = read()\n    if x == 'limit':\n        use()\n", ""},
		{"go", "func f(){ limit := read(); if limitless { use() /* limit */ } }", ""},
		{"go", "func f(){ limit, err := read(); if limit > 0 { use() } }", ""},
		{"go", "func f(){ limit := read(); /*" + strings.Repeat("x", 257) + "*/ if limit > 0 { use() } }", ""},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			src := []byte(tc.code)
			tree := grammar.ParseFragment(tc.lang, src)
			if tree == nil {
				t.Fatal("missing tree")
			}
			defer tree.Close()
			root := tree.RootNode()
			fn := root.NamedChild(0)
			if fn.Kind() == "class_declaration" {
				fn = fn.ChildByFieldName("body").NamedChild(0)
			}
			list := StatementList(CallableBody(fn))
			if list == nil {
				t.Fatalf("missing statements: %s", root.ToSexp())
			}
			var stmts []*sitter.Node
			for i := uint(0); i < list.NamedChildCount(); i++ {
				if s := StatementNode(list.NamedChild(i)); s != nil {
					stmts = append(stmts, s)
				}
			}
			if len(stmts) != 2 {
				t.Fatalf("got %d statements: %s", len(stmts), list.ToSexp())
			}
			if got := StatementInput(stmts[0], stmts[1], src); got != tc.want {
				t.Errorf("input %q, want %q in %s", got, tc.want, list.ToSexp())
			}
		})
	}
}
