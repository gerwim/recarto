// Package gomethods compares Go method sets in an indexed checkout. It
// checks declarations only. Its importer never invokes the go command,
// downloads dependencies or executes code from the project.
package gomethods

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"path"
	"slices"
	"strconv"
)

// Builder collects source declarations. The zero value is ready to use.
// Build consumes the builder. None of the source buffers are retained.
type Builder struct {
	fset     *token.FileSet
	files    map[string][]*ast.File
	external map[string]map[string]bool
}

// Add accepts an import path, a worktree-relative file name and its bytes.
// Follow the host's default build constraints independently of the files
// found on disk. A malformed source file cannot prove a relationship.
func (b *Builder) Add(pkg, name string, src []byte) {
	bc := build.Default
	bc.OpenFile = func(string) (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(src)), nil }
	if ok, _ := bc.MatchFile(".", path.Base(name)); !ok {
		return
	}
	if b.fset == nil {
		b.fset = token.NewFileSet()
	}
	f, err := parser.ParseFile(b.fset, name, src, parser.SkipObjectResolution)
	if err != nil || f.Name.Name == "_" {
		return
	}
	f.Decls = slices.DeleteFunc(f.Decls, func(d ast.Decl) bool {
		switch decl := d.(type) {
		case *ast.GenDecl:
			return decl.Tok != token.IMPORT && decl.Tok != token.TYPE && decl.Tok != token.CONST
		case *ast.FuncDecl:
			decl.Body = nil
			return decl.Recv == nil
		}
		return true
	})
	if b.files == nil {
		b.files = make(map[string][]*ast.File)
		b.external = make(map[string]map[string]bool)
	}
	b.files[pkg] = append(b.files[pkg], f)
	b.selectors(f)
}

// Imported types outside the index have nominal identity only. Preserve
// aliases at the import site and distinguish packages by their full path.
// In particular, two unknown types must not both become types.Invalid:
// the checker would consider the parameter types identical.
func (b *Builder) selectors(f *ast.File) {
	imports := make(map[string]string, len(f.Imports))
	for _, imp := range f.Imports {
		p, err := strconv.Unquote(imp.Path.Value)
		if err != nil {
			continue
		}
		name := path.Base(p)
		if imp.Name != nil {
			name = imp.Name.Name
		}
		imports[name] = p
	}
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || !sel.Sel.IsExported() {
			return true
		}
		id, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		if p := imports[id.Name]; p != "" {
			if b.external[p] == nil {
				b.external[p] = make(map[string]bool)
			}
			b.external[p][sel.Sel.Name] = true
		}
		return false
	})
}

type checker struct {
	*Builder
	ctx      context.Context
	packages map[string]*types.Package
	errors   []token.Pos
}

func (c *checker) Import(pkg string) (*types.Package, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	if pkg == "unsafe" {
		return types.Unsafe, nil
	}
	if p, seen := c.packages[pkg]; seen {
		if p == nil {
			return nil, fmt.Errorf("import cycle at %q", pkg)
		}
		return p, nil
	}
	c.packages[pkg] = nil
	var p *types.Package
	if files := c.files[pkg]; len(files) > 0 {
		cfg := types.Config{IgnoreFuncBodies: true, DisableUnusedImportCheck: true, Importer: c, Error: func(err error) {
			if e, ok := err.(types.Error); ok {
				c.errors = append(c.errors, e.Pos)
			}
		}}
		// The checker returns partial packages for incomplete checkouts.
		// Exclude incomplete declarations below, retaining unrelated ones.
		p, _ = cfg.Check(pkg, c.fset, files, nil)
	} else {
		p = types.NewPackage(pkg, path.Base(pkg))
		for name := range c.external[pkg] {
			obj := types.NewTypeName(token.NoPos, p, name, nil)
			types.NewNamed(obj, types.NewStruct(nil, nil), nil)
			p.Scope().Insert(obj)
		}
		p.MarkComplete()
	}
	c.packages[pkg] = p
	return p, nil
}
