package grammar

import (
	"bytes"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// MayHaveTemplate screens unchanged C headers during a parser upgrade.
// A byte match alone never changes a file's language.
func MayHaveTemplate(src []byte) bool {
	return bytes.Contains(src, []byte(templateKeyword))
}

// Macros can leave syntax errors in both grammars. Require a complete
// template declaration and strictly fewer errors than C before choosing
// a partial C++ parse. A damaged C file, a string or a comment mentioning
// templates is insufficient.
func preferTemplateHeader(c, cpp *sitter.Tree, src []byte) bool {
	if !c.RootNode().HasError() || !MayHaveTemplate(src) {
		return false
	}
	errors, template := headerErrors(cpp, src)
	if !template {
		return false
	}
	original, _ := headerErrors(c, nil)
	return errors < original
}

// An outer recovery node can span a whole header, including intact
// declarations. Count individual errors and missing tokens inside it.
// Only the C++ pass looks for an unconditional template. An extension
// behind a __cplusplus guard can belong to an otherwise ordinary C API.
func headerErrors(tree *sitter.Tree, cpp []byte) (count int, template bool) {
	cursor := tree.Walk()
	defer cursor.Close()
	var guardedUntil uint
	for {
		n := cursor.Node()
		if n.IsError() || n.IsMissing() {
			count++
		}
		search := cpp != nil && !template && n.StartByte() >= guardedUntil
		if search {
			switch n.Kind() {
			case "template_declaration":
				template = !n.HasError()
			case "preproc_ifdef", "preproc_if", "preproc_elif":
				condition := n.ChildByFieldName("condition")
				if condition == nil {
					condition = n.ChildByFieldName("name")
				}
				if condition != nil && bytes.Contains(cpp[condition.StartByte():condition.EndByte()], []byte("__cplusplus")) {
					guardedUntil = n.EndByte()
				}
			}
		}
		if (n.HasError() || search) && cursor.GotoFirstChild() {
			continue
		}
		for !cursor.GotoNextSibling() {
			if !cursor.GotoParent() {
				return count, template
			}
		}
	}
}
