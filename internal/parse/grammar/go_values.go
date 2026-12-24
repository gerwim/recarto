package grammar

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Go 1.26 permits new(value). A grammar expecting only a type can put
// the rest of the file inside one error node, even across declarations.
// Retry with ordinary call syntax only for expressions in a valid Go AST.
// Tree-sitter ranges and all spellings read from src stay unchanged.
func goValueCalls(src []byte) []byte {
	if !possibleGoNew(src) {
		return nil
	}
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return nil
	}
	var masked []byte
	for n := range ast.Preorder(file) {
		call, ok := n.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			continue
		}
		fn, ok := call.Fun.(*ast.Ident)
		if !ok || fn.Name != "new" || !goValue(call.Args[0]) {
			continue
		}
		if masked == nil {
			masked = bytes.Clone(src)
		}
		offset := fset.PositionFor(fn.Pos(), false).Offset
		copy(masked[offset:], "get")
	}
	return masked
}

// Keep identifiers and possible type expressions as parsed, especially
// new(T) and new(*T), which supply receiver bindings.
func goValue(arg ast.Expr) bool {
	switch x := ast.Unparen(arg).(type) {
	case *ast.BasicLit, *ast.CallExpr, *ast.BinaryExpr, *ast.UnaryExpr, *ast.CompositeLit, *ast.FuncLit, *ast.SliceExpr, *ast.TypeAssertExpr:
		return true
	case *ast.SelectorExpr:
		_, pkg := x.X.(*ast.Ident)
		return !pkg
	case *ast.IndexExpr:
		return goValue(x.Index)
	case *ast.StarExpr:
		return goValue(x.X)
	}
	return false
}

func retryGoValues(src []byte) *sitter.Tree {
	masked := goValueCalls(src)
	if masked == nil {
		return nil
	}
	tree, err := parse("go", masked, nil)
	if err != nil {
		return nil
	}
	if tree.RootNode().HasError() {
		tree.Close()
		return nil
	}
	return tree
}

// NeedsGoValueRefresh limits upgrades to files whose old syntax tree
// was damaged and whose new tree is clean. Ordinary allocations are
// common and must not trigger a full rewrite of their declarations.
func NeedsGoValueRefresh(src []byte) bool {
	if !possibleGoNew(src) {
		return false
	}
	src = parserBytes(src)
	prev, err := parse("go", src, nil)
	if err != nil {
		return true
	}
	damaged := prev.RootNode().HasError()
	prev.Close()
	if !damaged {
		return false
	}
	next := retryGoValues(src)
	if next == nil {
		return false
	}
	next.Close()
	return true
}

func possibleGoNew(src []byte) bool {
	for {
		i := bytes.Index(src, []byte("new"))
		if i < 0 {
			return false
		}
		src = bytes.TrimLeft(src[i+3:], " \t\r\n")
		if len(src) > 0 && (src[0] == '(' || src[0] == '/') {
			return true
		}
	}
}
