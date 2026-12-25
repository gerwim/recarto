package parse

import (
	"strings"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// CallableBody finds the body of this declaration, including direct
// export or decorator wrappers. Only unwrap syntax that belongs to
// the declaration. A nested callback could have a different contract.
func CallableBody(n *sitter.Node) *sitter.Node {
	if n == nil {
		return nil
	}
	for n != nil && n.Kind() == "template_declaration" {
		var inner *sitter.Node
		for i := int(n.NamedChildCount()) - 1; i >= 0; i-- {
			if c := n.NamedChild(uint(i)); !c.IsExtra() {
				inner = c
				break
			}
		}
		n = inner
	}
	if n == nil {
		return nil
	}
	if n.HasError() {
		// C and C++ visibility or inline macros before the return type can
		// mark the signature with an error while leaving a clean block body.
		if n.Kind() == "function_definition" {
			if b := n.ChildByFieldName("body"); b != nil && b.Kind() == "compound_statement" && !b.HasError() && b.EndByte() == n.EndByte() {
				return b
			}
		}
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

// MinNestedBlockBytes restricts sub-statement decomposition to large
// outer control structures that can exceed a compact task budget alone.
const MinNestedBlockBytes = 480

// SpanRange identifies a self-headed branch, case arm, or handler clause
// inside an outer control statement.
type SpanRange struct {
	Node      *sitter.Node
	StartByte uint
	EndByte   uint
	StartRow  uint
}

// NestedBlock describes an inner sequence of statements or self-headed
// branch arms within a large outer control statement. Conditional marks
// blocks whose execution depends on an enclosing branch condition so bare
// exits inside that branch are never lifted without an inner guard.
type NestedBlock struct {
	List        *sitter.Node
	Arms        []SpanRange
	Conditional bool
}

// NestedBlocks decomposes large loops, multi-way switches, try/with
// wrappers, and if/else-if chains one level at a time.
func NestedBlocks(stmt *sitter.Node) []NestedBlock {
	if stmt == nil || stmt.HasError() || stmt.EndByte()-stmt.StartByte() < MinNestedBlockBytes {
		return nil
	}
	kind := stmt.Kind()
	if isSwitchArm(kind) {
		if list := armStatementList(stmt); list != nil {
			return []NestedBlock{{List: list, Conditional: true}}
		}
		return nil
	}
	switch kind {
	case "for_statement", "for_in_statement", "for_of_statement", "for_range_loop",
		"enhanced_for_statement", "foreach_statement", "for_expression", "for",
		"while_statement", "while_expression", "while", "until", "do_statement", "loop_expression":
		body := stmt.ChildByFieldName("body")
		if body == nil && stmt.NamedChildCount() > 0 {
			for i := int(stmt.NamedChildCount()) - 1; i >= 0; i-- {
				if c := stmt.NamedChild(uint(i)); !c.IsExtra() {
					body = c
					break
				}
			}
		}
		if list := innerStatementList(body); list != nil {
			return []NestedBlock{{List: list}}
		}
	case "try_statement", "try_with_resources_statement", "try_expression",
		"with_statement", "using_statement", "synchronized_statement", "begin":
		var out []NestedBlock
		if list := innerStatementList(stmt.ChildByFieldName("body")); list != nil {
			out = append(out, NestedBlock{List: list})
		}
		var handlers []SpanRange
		var bodies []*sitter.Node
		for i := uint(0); i < min(stmt.NamedChildCount(), 256); i++ {
			c := stmt.NamedChild(i)
			switch c.Kind() {
			case "catch_clause", "except_clause", "rescue", "finally_clause", "finally_block", "finally":
				handlers = append(handlers, SpanRange{Node: c, StartByte: c.StartByte(), EndByte: c.EndByte(), StartRow: c.StartPosition().Row})
				if c.EndByte()-c.StartByte() >= MinNestedBlockBytes {
					bodies = append(bodies, c.ChildByFieldName("body"))
				}
			}
		}
		if len(handlers) > 0 {
			out = append(out, NestedBlock{Arms: handlers})
		}
		for _, b := range bodies {
			if list := innerStatementList(b); list != nil {
				out = append(out, NestedBlock{List: list, Conditional: true})
			}
		}
		return out
	case "switch_statement", "switch_expression", "expression_switch_statement",
		"type_switch_statement", "select_statement", "match_expression",
		"match_statement", "when_expression", "case", "case_match":
		container := switchContainer(stmt)
		var arms []SpanRange
		for i := uint(0); i < min(container.NamedChildCount(), 256); i++ {
			c := container.NamedChild(i)
			if isSwitchArm(c.Kind()) && !c.HasError() {
				arms = append(arms, SpanRange{Node: c, StartByte: c.StartByte(), EndByte: c.EndByte(), StartRow: c.StartPosition().Row})
			}
		}
		if len(arms) > 0 {
			return []NestedBlock{{Arms: arms}}
		}
	case "if_statement", "if_expression", "if", "unless":
		return nestedIfBlocks(stmt)
	}
	return nil
}

func innerStatementList(body *sitter.Node) *sitter.Node {
	if body == nil || body.HasError() {
		return nil
	}
	if list := StatementList(body); list != nil {
		return list
	}
	switch body.Kind() {
	case "colon_block", "then", "do", "else":
		for i := uint(0); i < min(body.NamedChildCount(), 256); i++ {
			c := body.NamedChild(i)
			if c.Kind() == "statement_list" || c.Kind() == "statements" {
				return c
			}
			if !c.IsExtra() {
				break
			}
		}
		return body
	case "control_structure_body":
		for i := uint(0); i < min(body.NamedChildCount(), 16); i++ {
			c := body.NamedChild(i)
			if !c.IsExtra() {
				return innerStatementList(c)
			}
		}
	}
	return nil
}

func switchContainer(stmt *sitter.Node) *sitter.Node {
	if body := stmt.ChildByFieldName("body"); body != nil {
		return body
	}
	for i := uint(0); i < min(stmt.NamedChildCount(), 16); i++ {
		c := stmt.NamedChild(i)
		switch c.Kind() {
		case "switch_body", "switch_block", "match_block", "compound_statement", "block", "colon_block":
			return c
		}
	}
	return stmt
}

func isSwitchArm(kind string) bool {
	switch kind {
	case "expression_case", "default_case", "type_case", "communication_case",
		"switch_case", "switch_default", "case_statement", "default_statement",
		"switch_block_statement_group", "switch_rule", "switch_section",
		"switch_expression_arm", "match_arm", "case_clause", "when_entry", "when", "in_clause":
		return true
	}
	return false
}

func armStatementList(arm *sitter.Node) *sitter.Node {
	for _, field := range []string{"body", "consequence"} {
		if b := arm.ChildByFieldName(field); b != nil {
			if list := innerStatementList(b); list != nil {
				return list
			}
		}
	}
	for i := uint(0); i < min(arm.NamedChildCount(), 16); i++ {
		c := arm.NamedChild(i)
		if list := innerStatementList(c); list != nil {
			return list
		}
	}
	return nil
}

func nestedIfBlocks(stmt *sitter.Node) []NestedBlock {
	var arms []SpanRange
	var bodies []*sitter.Node
	consequence := ifConsequence(stmt)
	if consequence != nil {
		bodies = append(bodies, consequence)
	}
	hasSiblings := false
	for i := uint(0); i < min(stmt.NamedChildCount(), 256); i++ {
		c := stmt.NamedChild(i)
		switch c.Kind() {
		case "elif_clause", "elseif_clause":
			if !hasSiblings && consequence != nil && consequence.EndByte() > stmt.StartByte() {
				arms = append(arms, SpanRange{StartByte: stmt.StartByte(), EndByte: consequence.EndByte(), StartRow: stmt.StartPosition().Row})
			}
			hasSiblings = true
			arms = append(arms, SpanRange{StartByte: c.StartByte(), EndByte: c.EndByte(), StartRow: c.StartPosition().Row})
			bodies = append(bodies, ifConsequence(c))
		case "else_clause":
			if !hasSiblings && consequence != nil && consequence.EndByte() > stmt.StartByte() {
				if next := elseIfChild(c); next != nil {
					arms = append(arms, SpanRange{StartByte: stmt.StartByte(), EndByte: consequence.EndByte(), StartRow: stmt.StartPosition().Row})
					collectChainedElseIf(next, &arms, &bodies)
					hasSiblings = true
					continue
				}
				arms = append(arms, SpanRange{StartByte: stmt.StartByte(), EndByte: consequence.EndByte(), StartRow: stmt.StartPosition().Row})
			}
			hasSiblings = true
			bodies = append(bodies, elseBody(c))
		}
	}
	if !hasSiblings {
		if alt := stmt.ChildByFieldName("alternative"); alt != nil && consequence != nil && consequence.EndByte() > stmt.StartByte() {
			arms = append(arms, SpanRange{StartByte: stmt.StartByte(), EndByte: consequence.EndByte(), StartRow: stmt.StartPosition().Row})
			collectChainedElseIf(alt, &arms, &bodies)
		}
	}
	var out []NestedBlock
	if len(arms) > 0 {
		out = append(out, NestedBlock{Arms: arms})
	}
	for _, b := range bodies {
		if b != nil && b.EndByte()-b.StartByte() >= MinNestedBlockBytes {
			if list := innerStatementList(b); list != nil {
				out = append(out, NestedBlock{List: list, Conditional: true})
			}
		}
	}
	return out
}

func ifConsequence(n *sitter.Node) *sitter.Node {
	if c := n.ChildByFieldName("consequence"); c != nil {
		return c
	}
	if b := n.ChildByFieldName("body"); b != nil {
		return b
	}
	cond := n.ChildByFieldName("condition")
	for i := uint(0); i < min(n.NamedChildCount(), 16); i++ {
		c := n.NamedChild(i)
		if !c.IsExtra() && (cond == nil || c.StartByte() >= cond.EndByte()) {
			if innerStatementList(c) != nil {
				return c
			}
		}
	}
	return nil
}

func elseIfChild(clause *sitter.Node) *sitter.Node {
	var only *sitter.Node
	for i := uint(0); i < min(clause.NamedChildCount(), 8); i++ {
		c := clause.NamedChild(i)
		if c.IsExtra() {
			continue
		}
		if only != nil {
			return nil
		}
		only = c
	}
	if only != nil {
		switch only.Kind() {
		case "if_statement", "if_expression", "if":
			return only
		}
	}
	return nil
}

func elseBody(clause *sitter.Node) *sitter.Node {
	if b := clause.ChildByFieldName("body"); b != nil {
		return b
	}
	for i := uint(0); i < min(clause.NamedChildCount(), 8); i++ {
		if c := clause.NamedChild(i); !c.IsExtra() {
			if innerStatementList(c) != nil {
				return c
			}
		}
	}
	return innerStatementList(clause)
}

func collectChainedElseIf(alt *sitter.Node, arms *[]SpanRange, bodies *[]*sitter.Node) {
	for cur := alt; cur != nil; {
		if cur.Kind() == "else_clause" {
			if next := elseIfChild(cur); next != nil {
				cur = next
				continue
			}
			*bodies = append(*bodies, elseBody(cur))
			return
		}
		switch cur.Kind() {
		case "if_statement", "if_expression", "if", "elsif":
			cons := ifConsequence(cur)
			if cons == nil {
				return
			}
			*arms = append(*arms, SpanRange{StartByte: cur.StartByte(), EndByte: cons.EndByte(), StartRow: cur.StartPosition().Row})
			*bodies = append(*bodies, cons)
			cur = cur.ChildByFieldName("alternative")
		default:
			*bodies = append(*bodies, cur)
			return
		}
	}
}
