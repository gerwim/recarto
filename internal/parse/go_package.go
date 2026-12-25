package parse

import (
	"cmp"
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
	parameters   map[string]bindingRanges
	dotImport    bool
}

func (g *goPackage) parameter(name string, scope bindingRange) {
	if g.parameters == nil {
		g.parameters = make(map[string]bindingRanges)
	}
	g.parameters[name] = append(g.parameters[name], scope)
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
		if decl.Kind() == "type_parameter_declaration" {
			g.parameter(name, scope)
		}
	case "expression_list":
		decl = decl.Parent()
		if decl.Kind() == "type_switch_statement" {
			// In the default or a multi-type case of v := v.(type)
			// v keeps its original type. Single-type cases add a
			// narrower binding separately.
			if value := decl.ChildByFieldName("value"); value != nil && value.Utf8Text(src) == name {
				return
			}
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
				g.parameter(name, bindingRangeOf(method))
				g.hidden[name] = append(g.hidden[name], bindingRangeOf(method))
			}
			return
		default:
			return
		}
	}
}

func (g *goPackage) finish(file string, root *sitter.Node, res *Result) {
	if len(g.parameters) != 0 {
		g.excludeTypeParameters(res)
	}
	g.receiverShadows(res)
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
			res.Exports = append(res.Exports, CallableExport{Symbol: i, Name: s.Name})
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

// A method on a type parameter cannot be bound to a concrete type
// with the same spelling. Its return type also stays unknown.
func (g *goPackage) excludeTypeParameters(res *Result) {
	for i := range res.Bindings {
		b := &res.Bindings[i]
		if g.parameters[b.TypeName].covers(b.StartByte) {
			b.TypeName = ""
		}
	}
	for i := range res.Symbols {
		s := &res.Symbols[i]
		if s.ResultType.Name == "" {
			continue
		}
		slots := strings.Split(s.ResultType.Name, ",")
		for j, name := range slots {
			if g.parameters[name].covers(s.NameByte) {
				slots[j] = ""
			}
		}
		s.ResultType.Name = strings.Join(slots, ",")
	}
}

// An inner range variable, anonymous parameter or inferred local may
// hide a typed receiver even when we don't know the new type. An empty
// binding masks the outer scope for direct and factory-derived lookups.
func (g *goPackage) receiverShadows(res *Result) {
	type local struct {
		name string
		bindingRange
	}
	known := make(map[local]bool)
	for _, b := range res.Bindings {
		if len(g.hidden[b.Name]) > 1 {
			known[local{b.Name, bindingRange{b.StartByte, b.ScopeEnd}}] = true
		}
	}
	for _, r := range res.Results {
		if len(g.hidden[r.Name]) > 1 {
			known[local{r.Name, bindingRange{r.StartByte, r.ScopeEnd}}] = true
		}
	}
	first := len(res.Bindings)
	for name, scopes := range g.hidden {
		if len(scopes) < 2 {
			continue
		}
		slices.SortFunc(scopes, func(a, b bindingRange) int { return cmp.Compare(a.start, b.start) })
		var end uint
		for _, scope := range scopes {
			if known[local{name, scope}] {
				end = max(end, scope.end)
			} else if scope.start < end && scope.end > scope.start {
				res.Bindings = append(res.Bindings, TypeBinding{Name: name, StartByte: scope.start, ScopeEnd: scope.end})
			}
		}
	}
	slices.SortFunc(res.Bindings[first:], func(a, b TypeBinding) int {
		return cmp.Or(cmp.Compare(a.StartByte, b.StartByte), cmp.Compare(a.Name, b.Name))
	})
}
