package parse

import (
	"bytes"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// StatementInput looks for a short assignment followed by a reference
// to the same spelling. Only the excerpt selector uses this hint.
// The syntax tree and the spelling are discarded after the request.
func StatementInput(previous, current *sitter.Node, src []byte) string {
	// Bound the extra context including comments between statements.
	if previous == nil || current == nil || current.EndByte() > uint(len(src)) ||
		previous.EndByte() > current.StartByte() || current.StartByte()-previous.StartByte() > 256 {
		return ""
	}
	name := assignedName(previous, src)
	if name == nil || name.EndByte()-name.StartByte() < 2 {
		return ""
	}
	word := src[name.StartByte():name.EndByte()]
	// Check an exact syntax node. A substring in a log message, a comment
	// or a longer identifier must not make a declaration part of a branch.
	offset := current.StartByte()
	end := min(current.EndByte(), offset+4096)
	for range 8 {
		i := bytes.Index(src[offset:end], word)
		if i < 0 {
			break
		}
		start := offset + uint(i)
		offset = start + uint(len(word))
		read := current.NamedDescendantForByteRange(start, offset)
		if read == nil || read.StartByte() != start || read.EndByte() != offset || read.Kind() != name.Kind() {
			continue
		}
		if before := read.PrevSibling(); before != nil {
			switch before.Kind() {
			case ".", "?.", "::", "->":
				continue
			}
		}
		if next := read.NextSibling(); next != nil && (next.Kind() == "=" || next.Kind() == ":=") {
			return ""
		}
		return string(word)
	}
	return ""
}

// Require a single identifier on the left of a standalone assignment or
// initializer. In particular, ignore keywords in calls and member writes.
func assignedName(stmt *sitter.Node, src []byte) *sitter.Node {
	i := bytes.IndexByte(src[stmt.StartByte():stmt.EndByte()], '=')
	if i < 0 {
		return nil
	}
	at := stmt.StartByte() + uint(i)
	op := stmt.DescendantForByteRange(at, at+1)
	if op == nil || op.Kind() != "=" && op.Kind() != ":=" {
		return nil
	}
	owner := op.Parent()
	if owner == nil {
		return nil
	}
	var name *sitter.Node
	switch owner.Kind() {
	case "variable_declarator", "var_spec":
		name = owner.ChildByFieldName("name")
	case "init_declarator":
		name = owner.ChildByFieldName("declarator")
	case "let_declaration":
		name = owner.ChildByFieldName("pattern")
	case "short_var_declaration", "assignment", "assignment_expression", "assignment_statement", "property_declaration":
		name = op.PrevNamedSibling()
	default:
		return nil
	}
	if name == nil {
		return nil
	}
	for n := owner; n.Id() != stmt.Id(); {
		if next := n.NextSibling(); next != nil && next.Kind() == "," {
			return nil
		}
		n = n.Parent()
		if n == nil {
			return nil
		}
		switch n.Kind() {
		case "local_variable_declaration", "local_declaration_statement", "declaration", "lexical_declaration", "variable_declaration", "var_declaration":
		default:
			return nil
		}
	}
	if (name.Kind() == "expression_list" || name.Kind() == "variable_declaration") && name.NamedChildCount() == 1 {
		name = name.NamedChild(0)
	}
	if name.Kind() == "identifier" || name.Kind() == "variable_name" {
		return name
	}
	return nil
}
