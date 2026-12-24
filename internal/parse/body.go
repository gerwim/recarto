package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// CallableBody finds the body of this declaration, including direct
// export or decorator wrappers. Only unwrap syntax that belongs to
// the declaration. A nested callback could have a different contract.
func CallableBody(n *sitter.Node) *sitter.Node {
	if n == nil || n.HasError() {
		return nil
	}
	switch n.Kind() {
	case "decorated_definition":
		n = n.ChildByFieldName("definition")
	case "export_statement":
		n = n.ChildByFieldName("declaration")
	case "binary_operator":
		// A direct assignment of a function in R.
		n = n.ChildByFieldName("rhs")
		if n == nil || n.Kind() != "function_definition" {
			return nil
		}
	}
	if n == nil {
		return nil
	}
	if n.Kind() == "lexical_declaration" || n.Kind() == "variable_declaration" {
		if !singleDeclaration(n) {
			return nil
		}
		for i := uint(0); i < n.NamedChildCount(); i++ {
			if child := n.NamedChild(i); !child.IsExtra() {
				n = child
				break
			}
		}
	}
	// Match the exact RHS shapes in the declaration queries. A wrapped
	// binding has a navigable callback, not a proven callable result.
	var field string
	switch n.Kind() {
	case "variable_declarator", "pair", "field_definition", "public_field_definition":
		field = "value"
	case "assignment_expression":
		field = "right"
	}
	if field != "" {
		n = n.ChildByFieldName(field)
		if n == nil {
			return nil
		}
		switch n.Kind() {
		case "arrow_function", "function_expression", "generator_function":
		case "call_expression":
			n = webCallback(n)
			if n == nil {
				return nil
			}
		default:
			return nil
		}
	}

	body := n.ChildByFieldName("body")
	if body == nil {
		body = unnamedBody(n)
	}
	if body != nil && body.Kind() == "function_body" && body.NamedChildCount() == 1 {
		if block := body.NamedChild(0); block.Kind() == "block" {
			return block
		}
	}
	return body
}

// Several grammars have no "body" field. Restrict each lookup to a
// direct child of the declaration, never an arbitrary descendant.
func unnamedBody(n *sitter.Node) *sitter.Node {
	switch n.Kind() {
	case "function_body": // the last sibling of a Dart declaration
		return n
	case "function_declaration":
		return namedChildOfKind(n, "function_body")
	case "function_definition":
		return namedChildOfKind(n, "block")
	case "method_definition":
		return namedChildOfKind(n, "compound_statement")
	case "function_statement":
		if script := namedChildOfKind(n, "script_block"); script != nil {
			return script.ChildByFieldName("script_block_body")
		}
	}
	return nil
}

// CallableBodyAt uses the same declaration extent as the index. Some
// definitions span siblings, e.g. an attribute and a Rust function, or
// a Dart signature and its body. Validate the entire prefix and end byte
// before using the last sibling, just as emitSymbol does at index time.
func CallableBodyAt(root *sitter.Node, start, end uint) *sitter.Node {
	if end <= start {
		return nil
	}
	n := root.NamedDescendantForByteRange(start, end)
	if n == nil {
		return nil
	}
	if n.StartByte() == start && n.EndByte() == end {
		if body := CallableBody(n); body != nil {
			return body
		}
	}
	part := n.FirstNamedChildForByte(start)
	if part == nil || part.StartByte() != start || part.EndByte() >= end {
		return nil
	}
	signature := false
	for ; part != nil && part.EndByte() < end; part = part.NextNamedSibling() {
		if part.HasError() {
			return nil
		}
		if part.IsExtra() {
			continue
		}
		switch part.Kind() {
		case "attribute_item", "annotation", "decorator":
		case "function_signature", "method_signature", "declaration":
			if signature {
				return nil
			}
			signature = true
		default:
			return nil
		}
	}
	if part == nil || part.EndByte() != end || signature != (part.Kind() == "function_body") {
		return nil
	}
	return CallableBody(part)
}

// StatementList returns only top-level statements. Never descend into
// a branch or loop to find a smaller fragment of a large statement.
func StatementList(body *sitter.Node) *sitter.Node {
	if body == nil {
		return nil
	}
	switch body.Kind() {
	case "block", "statement_block", "compound_statement", "function_body", "braced_expression":
	case "script_block_body":
		// Named begin/process/end blocks cannot be split like siblings.
		return body.ChildByFieldName("statement_list")
	case "body_statement":
		// A method-level rescue or ensure also covers preceding siblings.
		if body.NamedChildCount() > 256 {
			return nil
		}
		for i := uint(0); i < body.NamedChildCount(); i++ {
			switch body.NamedChild(i).Kind() {
			case "rescue", "ensure", "else":
				return nil
			}
		}
	default:
		return nil
	}
	// Go and Swift group the statements in a list. Comments can be siblings
	// of that list, so its position in the block isn't fixed.
	for i := uint(0); i < min(body.NamedChildCount(), 256); i++ {
		list := body.NamedChild(i)
		if list.Kind() == "statement_list" || list.Kind() == "statements" {
			return list
		}
		if !list.IsExtra() {
			break
		}
	}
	return body
}

// StatementNode returns the executable part of a top-level statement.
// Comments and documentation literals do not establish behavior. The
// caller retains the original statement's extent for source delivery.
func StatementNode(n *sitter.Node) *sitter.Node {
	if n.IsExtra() || n.Kind() == "empty_statement" || strings.Contains(n.Kind(), "comment") {
		return nil
	}
	if n.Kind() == "expression_statement" && n.NamedChildCount() == 1 {
		n = n.NamedChild(0)
		if n.Kind() == "string" || n.Kind() == "concatenated_string" {
			return nil
		}
	}
	return n
}

// FinallyClause returns a complete cleanup clause. It runs on leaving
// the try statement. Never lift a nested clause out of its condition.
func FinallyClause(stmt *sitter.Node) *sitter.Node {
	switch stmt.Kind() {
	case "try_statement", "try_with_resources_statement", "try_expression":
		if n := stmt.NamedChildCount(); n > 0 && !stmt.HasError() {
			last := stmt.NamedChild(n - 1)
			switch last.Kind() {
			case "finally_clause", "finally_block", "finally":
				return last
			}
		}
	}
	return nil
}

// StatementFlow identifies branches and explicit exits at the current
// level. Some grammars omit a field name for the condition or return.
func StatementFlow(n *sitter.Node) (control, terminal bool) {
	switch n.Kind() {
	case "if", "unless", "if_expression", "if_statement", "guard_statement",
		"expression_switch_statement", "type_switch_statement", "select_statement",
		"switch_expression", "switch_statement", "when_expression", "match_expression",
		"match_statement", "case_statement", "case", "case_match":
		return true, false
	case "return", "return_statement", "return_expression", "raise_statement",
		"throw_statement", "throw_expression", "control_transfer_statement", "flow_control_statement":
		return false, true
	}
	return n.ChildByFieldName("condition") != nil || n.ChildByFieldName("body") != nil, false
}

// BodyForm records positive evidence of executable syntax. A missing
// body can mean a signature, an unsupported grammar or a parse error.
// The ordering is persisted in the code index.
type BodyForm uint8

const (
	BodyUnknown  BodyForm = iota
	BodySimple            // expression or at most one top-level statement
	BodyCompound          // multiple top-level statements
)

func callableForm(n *sitter.Node) BodyForm {
	body := CallableBody(n)
	if body == nil {
		return BodyUnknown
	}
	list := StatementList(body)
	if list == nil {
		return BodySimple
	}
	seen := false
	for i := uint(0); i < min(list.NamedChildCount(), 256); i++ {
		if StatementNode(list.NamedChild(i)) == nil {
			continue
		}
		if seen {
			return BodyCompound
		}
		seen = true
	}
	return BodySimple
}
