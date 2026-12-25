package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// A caller in the same package can use unqualified result types. Keep
// an empty slot for imported types, unnamed composites and other types
// we cannot identify. Go identifiers cannot themselves contain a comma.
func goResultType(n *sitter.Node, src []byte) string {
	switch n.Kind() {
	case "function_declaration", "method_declaration", "method_elem":
	default:
		return ""
	}
	result := n.ChildByFieldName("result")
	if result == nil || result.HasError() {
		return ""
	}
	local := func(typ *sitter.Node) string {
		name := goType(typ, src)
		if strings.Contains(name, ".") {
			return ""
		}
		return name
	}
	if result.Kind() != "parameter_list" {
		return local(result)
	}
	var types []string
	for i, count := uint(0), result.NamedChildCount(); i < count; i++ {
		param := result.NamedChild(i)
		if param.IsExtra() {
			continue
		}
		if param.Kind() != "parameter_declaration" {
			return ""
		}
		name := local(param.ChildByFieldName("type"))
		names := 0
		for j, c := uint(0), param.ChildCount(); j < c; j++ {
			if param.FieldNameForChild(uint32(j)) == "name" {
				names++
			}
		}
		for range max(1, names) {
			types = append(types, name)
		}
	}
	return strings.Join(types, ",")
}

// Track the producer site, even when its return type is still unknown.
// Resolve will only use a unique, confident package or method binding.
func (f *extraction) goCall(m *match, e *Edge) {
	if m.node.Kind() != "call_expression" {
		return
	}
	e.CallEnd = m.node.EndByte()
	if m.receiver != nil && m.receiver.Kind() == "call_expression" && !m.receiver.HasError() {
		f.Results = append(f.Results, ResultUse{ProducerEnd: m.receiver.EndByte(), Name: e.Recv,
			StartByte: e.StartByte, ScopeEnd: e.StartByte + 1})
	}
}

// One expression can supply a group of inferred variables. Keep blanks
// in the count and check the number of results again at resolution.
func (f *extraction) goResultBinding(decl *sitter.Node) {
	left, right := decl.ChildByFieldName("left"), decl.ChildByFieldName("right")
	if decl.Kind() == "var_spec" {
		left, right = decl, decl.ChildByFieldName("value")
	}
	if left == nil || right == nil || right.NamedChildCount() != 1 || right.NamedChild(0).Kind() != "call_expression" || decl.HasError() {
		return
	}
	call, scope := right.NamedChild(0), goLocalScope(decl)
	if scope == nil || f.text(call.ChildByFieldName("function")) == "new" {
		return
	}
	start := len(f.Results)
	for i, count := uint(0), left.NamedChildCount(); i < count; i++ {
		name := left.NamedChild(i)
		if name == nil || name.Kind() != "identifier" {
			continue
		}
		f.Results = append(f.Results, ResultUse{ProducerEnd: call.EndByte(), Name: f.text(name),
			StartByte: decl.EndByte(), ScopeEnd: scope.EndByte(), Index: len(f.Results) - start})
	}
	for i := start; i < len(f.Results); i++ {
		f.Results[i].Count = len(f.Results) - start
	}
}
