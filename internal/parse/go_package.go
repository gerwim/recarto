package parse

import (
	"path"
	"slices"
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// An unqualified Go call looks up a declaration across a directory's
// package files. Only a function with a body can be the destination, but
// other declarations still compete for its name (including build variants).
type goPackage struct {
	declarations map[string]int
	hidden       map[string]bindingRanges
	dotImport    bool
}

func (g *goPackage) binding(n *sitter.Node, src []byte) {
	name := n.Utf8Text(src)
	if name == "_" || name == "" {
		return
	}
	decl := n.Parent()
	var scope bindingRange
	switch decl.Kind() {
	case "import_spec":
		if name == "." {
			g.dotImport = true
			return
		}
		scope = bindingRange{0, uint(len(src))}
	case "parameter_declaration", "variadic_parameter_declaration", "type_parameter_declaration":
		// Includes receivers, named results, closures and type parameters.
		scope = bindingRangeOf(decl.Parent().Parent())
	case "expression_list":
		decl = decl.Parent()
		if decl.Kind() == "type_switch_statement" {
			scope = bindingRangeOf(decl)
		} else if block := goLocalScope(decl); block != nil {
			scope = bindingRange{decl.EndByte(), block.EndByte()}
		}
	default:
		block := goLocalScope(decl)
		if block == nil {
			g.declarations[name]++
			return
		}
		scope = bindingRange{decl.EndByte(), block.EndByte()}
		if decl.Kind() == "type_spec" || decl.Kind() == "type_alias" {
			scope.start = n.StartByte()
		}
	}
	g.hidden[name] = append(g.hidden[name], scope)
}

// In a generic method receiver, Box[T] declares T for the entire method.
// A call spelled T(x) there is a conversion, not the package function T.
func (g *goPackage) receiver(typ, method *sitter.Node, src []byte) {
	for typ != nil {
		switch typ.Kind() {
		case "pointer_type", "parenthesized_type":
			typ = typ.NamedChild(0)
		case "generic_type":
			args := typ.ChildByFieldName("type_arguments")
			if args == nil {
				return
			}
			for i, n := uint(0), args.NamedChildCount(); i < n; i++ {
				name := args.NamedChild(i).Utf8Text(src)
				g.hidden[name] = append(g.hidden[name], bindingRangeOf(method))
			}
			return
		default:
			return
		}
	}
}

func (g *goPackage) finish(file string, root *sitter.Node, res *Result) {
	base := path.Base(file)
	if res.Package == "" || res.Package == "_" || strings.HasPrefix(base, "_") || strings.HasPrefix(base, ".") {
		res.Package = ""
		return
	}
	for _, s := range res.Symbols {
		if s.Kind == "function" && s.Name != "_" && s.Name != "init" {
			g.declarations[s.Name]++
		}
	}
	for name := range g.declarations {
		res.PackageNames = append(res.PackageNames, name)
	}
	slices.Sort(res.PackageNames)
	var skipped bindingRanges
	if root.HasError() {
		for i, count := uint(0), root.NamedChildCount(); i < count; i++ {
			decl := root.NamedChild(i)
			if !decl.HasError() {
				continue
			}
			if !isolatedDeclaration(decl) {
				return
			}
			skipped = append(skipped, bindingRangeOf(decl))
		}
	}
	for i, s := range res.Symbols {
		if s.Kind == "function" && s.BodyForm != BodyUnknown && g.declarations[s.Name] == 1 && !skipped.covers(s.NameByte) {
			res.Exports = append(res.Exports, FunctionExport{Symbol: i, Name: s.Name})
		}
	}
	for i, e := range res.Edges {
		if e.Kind != "calls" || e.Recv != "" || e.Syntax != "" || skipped.covers(e.StartByte) {
			continue
		}
		// A dot import can only supply exported names.
		if (g.dotImport && startsUpper(e.DstName)) || g.hidden[e.DstName].covers(e.StartByte) {
			continue
		}
		res.Imported = append(res.Imported, ImportedCall{Edge: i, Module: res.Package, Name: e.DstName})
	}
}
