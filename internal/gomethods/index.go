package gomethods

import (
	"context"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
)

// Root identifies a bare or package-qualified name or one declaration.
type Root struct {
	Name, Package, Path string
	Line                int
}

// Match is a concrete type for down, an interface for up. Pointer says
// that only *T, not T, supplies every method the interface requires.
type Match struct {
	Name, Path      string
	Line            int
	Pointer, Struct bool
}

type declaration struct {
	Root
	named *types.Named
	iface *types.Interface
}

// Index retains named types and positions, without the syntax trees.
type Index struct {
	types      []declaration
	interfaces []declaration
	invalid    map[token.Pos]bool
}

func (b *Builder) Build(ctx context.Context) (*Index, error) {
	c := &checker{Builder: b, ctx: ctx, packages: make(map[string]*types.Package)}
	packages := slices.Sorted(maps.Keys(b.files))
	for _, pkg := range packages {
		if _, err := c.Import(pkg); err != nil {
			return nil, err
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	idx := &Index{invalid: c.invalidDeclarations()}
	for _, pkg := range packages {
		p := c.packages[pkg]
		scope := p.Scope()
		for _, name := range scope.Names() {
			obj, ok := scope.Lookup(name).(*types.TypeName)
			if !ok || obj.IsAlias() {
				continue
			}
			t, ok := obj.Type().(*types.Named)
			if !ok || t.TypeParams().Len() != 0 || t.Underlying() == types.Typ[types.Invalid] {
				continue
			}
			// Ignore //line directives. The code graph and snippet reader both
			// use physical worktree positions.
			pos := b.fset.PositionFor(obj.Pos(), false)
			d := declaration{Root: Root{Name: name, Package: p.Name(), Path: pos.Filename, Line: pos.Line}, named: t}
			if iface, ok := t.Underlying().(*types.Interface); ok {
				if iface.IsMethodSet() && iface.NumMethods() > 0 && idx.complete(t, make(map[types.Type]bool)) {
					d.iface = iface
					idx.interfaces = append(idx.interfaces, d)
				}
			} else {
				idx.types = append(idx.types, d)
			}
		}
	}
	return idx, nil
}

// Map each diagnostic to its declaration. Without this guard, the checker
// can accept a partial interface after silently dropping an unknown base.
func (c *checker) invalidDeclarations() map[token.Pos]bool {
	invalid := make(map[token.Pos]bool)
	if len(c.errors) == 0 {
		return invalid
	}
	slices.Sort(c.errors)
	mark := func(n ast.Node, name *ast.Ident) {
		i, _ := slices.BinarySearch(c.errors, n.Pos())
		if i < len(c.errors) && c.errors[i] < n.End() {
			invalid[name.Pos()] = true
		}
	}
	for _, files := range c.files {
		for _, f := range files {
			for _, decl := range f.Decls {
				switch d := decl.(type) {
				case *ast.FuncDecl:
					mark(d, d.Name)
				case *ast.GenDecl:
					for _, spec := range d.Specs {
						if t, ok := spec.(*ast.TypeSpec); ok {
							mark(t, t.Name)
						}
					}
				}
			}
		}
	}
	return invalid
}

// A missing embedded type can contribute required methods to an interface
// or make a promoted method ambiguous. Follow only the embedded fields,
// allowing recursive pointer embeddings and shared subtrees.
func (idx *Index) complete(t types.Type, seen map[types.Type]bool) bool {
	t = types.Unalias(t)
	if p, ok := t.(*types.Pointer); ok {
		t = types.Unalias(p.Elem())
	}
	if seen[t] {
		return true
	}
	seen[t] = true
	if n, ok := t.(*types.Named); ok {
		obj := n.Obj()
		// Only errors in embedded fields can change a struct's method
		// set. A named payload field can have an unavailable type.
		_, structure := n.Underlying().(*types.Struct)
		if !structure && idx.invalid[obj.Pos()] || obj.Pkg() != nil && !obj.Pos().IsValid() {
			return false
		}
	}
	switch u := t.Underlying().(type) {
	case *types.Interface:
		for base := range u.EmbeddedTypes() {
			if !idx.complete(base, seen) {
				return false
			}
		}
	case *types.Struct:
		for field := range u.Fields() {
			if field.Embedded() && !idx.complete(field.Type(), seen) {
				return false
			}
		}
	case *types.Basic:
		return u.Kind() != types.Invalid
	}
	return true
}

func (r Root) matches(d declaration) bool {
	if r.Name != d.Name || r.Path != "" && (r.Path != d.Path || r.Line != 0 && r.Line != d.Line) {
		return false
	}
	return r.Package == "" || r.Package == d.Package || r.Package == d.named.Obj().Pkg().Path()
}

// Lookup tests just the requested roots, avoiding all interface/type pairs.
func (idx *Index) Lookup(root Root, up bool) []Match {
	roots, others := idx.interfaces, idx.types
	if up {
		roots, others = others, roots
	}
	var out []Match
	for _, d := range roots {
		if !root.matches(d) {
			continue
		}
		for _, candidate := range others {
			concrete, iface := candidate, d
			if up {
				concrete, iface = d, candidate
			}
			pointer, ok := idx.implements(concrete.named, iface.iface)
			if !ok {
				continue
			}
			_, isStruct := candidate.named.Underlying().(*types.Struct)
			out = append(out, Match{Name: candidate.Name, Path: candidate.Path, Line: candidate.Line, Pointer: pointer, Struct: isStruct})
		}
	}
	return out
}

func (idx *Index) implements(t *types.Named, iface *types.Interface) (bool, bool) {
	pointer := !types.Implements(t, iface)
	var recv types.Type = t
	if pointer {
		recv = types.NewPointer(t)
		if !types.Implements(recv, iface) {
			return false, false
		}
	}
	for m := range iface.Methods() {
		obj, path, _ := types.LookupFieldOrMethod(recv, false, m.Pkg(), m.Name())
		if obj == nil || idx.invalid[obj.Pos()] || len(path) > 1 && !idx.complete(t, make(map[types.Type]bool)) {
			return false, false
		}
	}
	return pointer, true
}
