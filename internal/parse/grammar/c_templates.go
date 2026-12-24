package grammar

import (
	"bytes"
	"regexp"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

const templateKeyword = "template"

var macroName = regexp.MustCompile(`^_*[A-Z][A-Z_0-9]*$`)

// An unexpanded export macro can be read as a return type and the
// template class that follows it as one malformed function. Retry once
// with just those markers blanked out. Require a template declaration
// at every recovered position and less damage to the file as a whole.
func recoverTemplateMacro(tree *sitter.Tree, src []byte, ranges []sitter.Range) *sitter.Tree {
	if !tree.RootNode().HasError() || !MayHaveTemplate(src) {
		return tree
	}
	masked, starts := maskTemplateMacros(tree, src)
	if masked == nil {
		return tree
	}
	retry, err := parse("cpp", masked, ranges)
	if err != nil {
		return tree
	}
	for _, start := range starts {
		if !recoveredTemplateAt(retry, start) {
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

func maskTemplateMacros(tree *sitter.Tree, src []byte) (masked []byte, starts []uint) {
	c := tree.Walk()
	defer c.Close()
	for {
		n := c.Node()
		if n.HasError() && (n.IsError() || n.Kind() == "function_definition") {
			typ := n.NamedChild(0)
			if start := templateAfterMarker(typ, n.StartByte(), src); start != 0 {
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
// template. The class documentation can appear between the two.
func templateAfterMarker(typ *sitter.Node, start uint, src []byte) uint {
	if typ == nil || typ.Kind() != "type_identifier" || typ.StartByte() != start || !macroName.Match(src[start:typ.EndByte()]) {
		return 0
	}
	next := skipComments(typ.NextSibling())
	if next == nil || next.StartByte() <= typ.EndByte() || !bytes.HasPrefix(src[next.StartByte():], []byte(templateKeyword)) {
		return 0
	}
	rest := src[typ.EndByte():next.StartByte()]
	end := bytes.IndexByte(rest, '\n')
	if end < 0 || len(bytes.TrimSpace(rest[:end])) != 0 {
		return 0
	}
	line := bytes.LastIndexByte(src[:start], '\n') + 1
	after := src[next.StartByte()+uint(len(templateKeyword)):]
	if len(bytes.TrimSpace(src[line:start])) != 0 || !bytes.HasPrefix(bytes.TrimLeft(after, " \t\n\r\v\f"), []byte("<")) {
		return 0
	}
	return next.StartByte()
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
