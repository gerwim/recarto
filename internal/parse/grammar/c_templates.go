package grammar

import (
	"bytes"
	"regexp"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

const (
	templateKeyword  = "template"
	namespaceKeyword = "namespace"
)

var macroName = regexp.MustCompile(`^_*[A-Z][A-Z_0-9]*$`)

// An unexpanded export macro can be read as a return type and the
// template or namespace that follows as one malformed function. Retry
// once with just those markers blanked out. Require the corresponding
// declaration at each position and less damage to the file as a whole.
func recoverCppMacros(tree *sitter.Tree, src []byte, ranges []sitter.Range, allowNamespace bool) *sitter.Tree {
	if !tree.RootNode().HasError() {
		return tree
	}
	if !MayHaveTemplate(src) && (!allowNamespace || !bytes.Contains(src, []byte(namespaceKeyword))) {
		return tree
	}
	masked, starts := maskCppMacros(tree, src, allowNamespace)
	if masked == nil {
		return tree
	}
	retry, err := parse("cpp", masked, ranges)
	if err != nil {
		return tree
	}
	for _, start := range starts {
		valid := recoveredTemplateAt
		if bytes.HasPrefix(src[start:], []byte(namespaceKeyword)) {
			valid = recoveredNamespaceAt
		}
		if !valid(retry, start) {
			retry.Close()
			return tree
		}
	}
	if syntaxDamage(retry) >= syntaxDamage(tree) {
		retry.Close()
		return tree
	}
	tree.Close()
	return retry
}

func maskCppMacros(tree *sitter.Tree, src []byte, allowNamespace bool) (masked []byte, starts []uint) {
	c := tree.Walk()
	defer c.Close()
	for {
		n := c.Node()
		if n.HasError() && (n.IsError() || n.Kind() == "function_definition") {
			typ := n.NamedChild(0)
			if start := declarationAfterMarker(typ, n.StartByte(), src, allowNamespace && n.Kind() == "function_definition"); start != 0 {
				if masked == nil {
					masked = bytes.Clone(src)
				}
				for i := typ.StartByte(); i < typ.EndByte(); i++ {
					masked[i] = ' '
				}
				starts = append(starts, start)
			}
		}
		if n.HasError() && c.GotoFirstChild() {
			continue
		}
		for !c.GotoNextSibling() {
			if !c.GotoParent() {
				return masked, starts
			}
		}
	}
}

// Only skip a standalone upper-case identifier on the line before a
// declaration. Documentation can appear between the two.
func declarationAfterMarker(typ *sitter.Node, start uint, src []byte, allowNamespace bool) uint {
	if typ == nil || typ.Kind() != "type_identifier" || typ.StartByte() != start || !macroName.Match(src[start:typ.EndByte()]) {
		return 0
	}
	next := skipComments(typ.NextSibling())
	if next == nil || next.StartByte() <= typ.EndByte() {
		return 0
	}
	rest := src[typ.EndByte():next.StartByte()]
	end := bytes.IndexByte(rest, '\n')
	if end < 0 || len(bytes.TrimSpace(rest[:end])) != 0 {
		return 0
	}
	line := bytes.LastIndexByte(src[:start], '\n') + 1
	if len(bytes.TrimSpace(src[line:start])) != 0 {
		return 0
	}
	if allowNamespace && next.Kind() == "identifier" && next.Utf8Text(src) == namespaceKeyword {
		return next.StartByte()
	}
	if !bytes.HasPrefix(src[next.StartByte():], []byte(templateKeyword)) {
		return 0
	}
	after := src[next.StartByte()+uint(len(templateKeyword)):]
	if !bytes.HasPrefix(bytes.TrimLeft(after, " \t\n\r\v\f"), []byte("<")) {
		return 0
	}
	return next.StartByte()
}

func recoveredNamespaceAt(tree *sitter.Tree, start uint) bool {
	n := tree.RootNode().NamedDescendantForByteRange(start, start+uint(len(namespaceKeyword)))
	if n == nil || n.Kind() != "namespace_definition" || n.StartByte() != start {
		return false
	}
	name, body := n.ChildByFieldName("name"), n.ChildByFieldName("body")
	if name == nil || name.HasError() || body == nil || body.ChildCount() < 2 {
		return false
	}
	open, close := body.Child(0), body.Child(body.ChildCount()-1)
	return open.Kind() == "{" && !open.IsMissing() && close.Kind() == "}" && !close.IsMissing()
}

func recoveredTemplateAt(tree *sitter.Tree, start uint) bool {
	n := tree.RootNode().NamedDescendantForByteRange(start, start+uint(len(templateKeyword)))
	if n == nil || n.Kind() != "template_declaration" || n.StartByte() != start {
		return false
	}
	params := n.ChildByFieldName("parameters")
	if params == nil || params.HasError() {
		return false
	}
	// The body may contain other unexpanded macros.
	decl := skipComments(params.NextSibling())
	return decl != nil && !decl.IsError() && !decl.IsMissing()
}
