package parse

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestUpstreamTagsCoverage is the trust ratchet for our extraction queries: it
// compares each language's query (queries/<lang>.scm) against the CANONICAL
// tags.scm shipped INSIDE the same grammar module we link (vendored verbatim in
// testdata/upstream/, so the comparison is pinned to the exact grammar version
// — a query from another version may not even compile). tags.scm is what
// GitHub code navigation runs, so it is the community's distilled list of
// "constructs that define or reference symbols" for the language.
//
// Two checks per language:
//
//  1. roots: every upstream definition/reference pattern's root node type must
//     be a node type our query mentions — a miss means a whole construct
//     (e.g. record_declaration) is invisible to us.
//  2. descendants: every named node type mentioned anywhere in an upstream
//     definition/reference pattern must appear somewhere in our query — a miss
//     means a variant shape (e.g. a parenthesized call) slips through a
//     construct we otherwise cover.
//
// Divergence is allowed ONLY via the allowlist below, where each entry states
// why we deliberately differ. When a grammar module is upgraded, re-vendor its
// tags.scm (cp $(go env GOMODCACHE)/github.com/tree-sitter/<grammar>@<ver>/queries/tags.scm
// testdata/upstream/<lang>-tags.scm) so the ratchet tracks upstream's learning.
//
// The reverse direction (our queries are richer: C# records, structs, enums,
// delegates, properties, constructors, attributes, receivers, type bindings)
// is intentional and proven by the integration suite, not by this test.
func TestUpstreamTagsCoverage(t *testing.T) {
	// Leaf/name-ish node types that appear inside nearly every pattern and carry
	// no construct information of their own.
	ignore := map[string]bool{
		"identifier": true, "property_identifier": true, "field_identifier": true,
		"package_identifier": true, "string": true, "number": true, "comment": true,
		"undefined": true, "null": true,
	}

	// allow lists the upstream node types we DELIBERATELY do not mirror.
	allow := map[string]map[string]string{
		"cpp": {
			"namespace_identifier": "cName walks the complete qualified_identifier, including nested namespaces and template scopes",
		},
		"ocaml": {
			"parameter":           "ocamlDefinition distinguishes parameterized let bindings from values",
			"fun_expression":      "ocamlDefinition checks let bodies for lambda expressions",
			"function_expression": "ocamlDefinition checks let bodies for pattern-matching functions",
		},
		"java": {
			"argument_list": "the entire method_invocation anchors the call, including calls with no arguments",
		},
		"dart": {
			"method_signature":                  "dartDefinition widens the inner signature to include the wrapper, annotations and body",
			"assignment_expression":             "writing a property is not evidence that a method was invoked",
			"assignable_expression":             "the left hand side of a property assignment, see assignment_expression",
			"argument":                          "match the argument_part itself, including zero-argument calls",
			"conditional_assignable_selector":   "dartReference inspects the preceding selector when an argument_part follows it",
			"unconditional_assignable_selector": "see conditional_assignable_selector",
		},
		"csharp": {
			"type_parameter_constraints_clause": "`where T : IFace` constraint mentions: textual type usages, answered by search_content; no graph tool consumes constraint edges",
			"type_parameter_constraint":         "see type_parameter_constraints_clause",
			"type":                              "wrapper inside type_parameter_constraint; same rationale",
			"variable_declaration":              "covered more richly by type BINDINGS (name→type with scope), which feed receiver resolution; textual type references are answered by search_content",
		},
		"go": {
			"type_identifier": "upstream tags every bare type mention as a reference; for us textual type usages are answered by search_content and typed dispatch by bindings — an edge per mention would bloat the graph with data no tool reads",
		},
		"typescript": {
			"lexical_declaration":  "our function-valued-variable defs anchor at variable_declarator, which both lexical_declaration and variable_declaration contain — same matches, tighter anchor",
			"variable_declaration": "see lexical_declaration",
			"export_statement":     "upstream's `module.exports`-style exported-constant defs; constants are not in our symbol taxonomy (search_content finds them)",
			"binary_expression":    "value position of the exported-constant pattern; see export_statement",
		},
		"javascript": {
			"lexical_declaration":  "our function-valued-variable defs anchor at variable_declarator, which both lexical_declaration and variable_declaration contain — same matches, tighter anchor",
			"variable_declaration": "see lexical_declaration",
			"export_statement":     "upstream's exported-constant defs; constants are not in our symbol taxonomy (search_content finds them)",
			"binary_expression":    "value position of the exported-constant pattern; see export_statement",
		},
		"python": {
			"module":               "upstream's module-level constant defs; constants are not in our symbol taxonomy (search_content finds them)",
			"expression_statement": "see module",
		},
	}

	// Every vendored grammar participates. Derived grammars must cover
	// the base patterns too, including the TSX dialect of TypeScript.
	files, err := filepath.Glob("testdata/upstream/*-tags.scm")
	if err != nil || len(files) == 0 {
		t.Fatalf("find upstream queries: %v", err)
	}
	upstreamFor := make(map[string][]string)
	for _, f := range files {
		base := filepath.Base(f)
		upstreamFor[strings.TrimSuffix(base, "-tags.scm")] = []string{base}
	}
	upstreamFor["cpp"] = append(upstreamFor["cpp"], "c-tags.scm")
	upstreamFor["typescript"] = append(upstreamFor["typescript"], "javascript-tags.scm")
	upstreamFor["tsx"] = upstreamFor["typescript"]
	allow["tsx"] = allow["typescript"]

	for lang, files := range upstreamFor {
		t.Run(lang, func(t *testing.T) {
			oursSrc, err := querySource(lang)
			if err != nil {
				t.Fatal(err)
			}
			if oursSrc == "" {
				t.Fatalf("no query source for %s", lang)
			}
			ourTypes := map[string]bool{}
			for _, p := range parseSCM(t, oursSrc) {
				for n := range p.allTypes {
					ourTypes[n] = true
				}
			}
			for _, f := range files {
				raw, err := os.ReadFile(filepath.Join("testdata", "upstream", f))
				if err != nil {
					t.Fatalf("read %s: %v", f, err)
				}
				for _, p := range parseSCM(t, string(raw)) {
					if !p.isDef && !p.isRef {
						continue // doc/locals helper patterns without a def/ref capture
					}
					check := func(n, where string) {
						if ignore[n] || ourTypes[n] || allow[lang][n] != "" {
							return
						}
						t.Errorf("%s (%s): upstream %s pattern uses node type %q (%s) — our %s.scm never mentions it; cover it or allowlist it with a justification",
							lang, f, p.class(), n, where, lang)
					}
					for n := range p.rootTypes {
						check(n, "pattern root")
					}
					for n := range p.allTypes {
						check(n, "descendant")
					}
				}
			}
		})
	}
}

// scmPattern is one top-level pattern of a .scm file: the named node types it
// mentions (roots = first level of named nodes) and whether any capture
// classifies it as a definition or reference pattern.
type scmPattern struct {
	rootTypes map[string]bool
	allTypes  map[string]bool
	isDef     bool
	isRef     bool
}

func (p scmPattern) class() string {
	if p.isDef {
		return "definition"
	}
	return "reference"
}

// parseSCM splits a tree-sitter query file into top-level patterns and
// extracts, per pattern, the named node types and capture classes. It
// understands the subset of query syntax the tag files use: named nodes,
// grouping parens, alternations [..], anchors ., field names `f:`, captures
// @x.y, predicates (#pred ...), quantifiers * + ?, wildcards (_), strings, and
// ; comments.
func parseSCM(t *testing.T, src string) []scmPattern {
	t.Helper()
	// Alternations and grouping parens both keep a pattern open. Only
	// named nodes add depth for the root/descendant distinction.
	type frame struct {
		close byte
		named bool
	}
	var stack []frame
	var patterns []scmPattern
	var cur *scmPattern
	depth := 0
	in := scmInput(src)
	for len(in) > 0 {
		c := in.next()
		switch c {
		case ';':
			in.skipLine()
		case '"':
			in.skipString(t)
		case '(', '[':
			if len(stack) == 0 {
				patterns = append(patterns, scmPattern{rootTypes: map[string]bool{}, allTypes: map[string]bool{}})
				cur = &patterns[len(patterns)-1]
			}
			f := frame{close: ']'}
			if c == '(' {
				f.close = ')'
				name := in.ident(false)
				if name != "" && name != "_" {
					cur.allTypes[name] = true
					if depth == 0 {
						cur.rootTypes[name] = true
					}
					f.named = true
					depth++
				}
			}
			stack = append(stack, f)
		case ')', ']':
			if len(stack) == 0 || stack[len(stack)-1].close != c {
				t.Fatalf("unexpected %q in query", c)
			}
			if stack[len(stack)-1].named {
				depth--
			}
			stack = stack[:len(stack)-1]
		case '@':
			if cur != nil {
				capture := in.ident(true)
				cur.isDef = cur.isDef || strings.HasPrefix(capture, "definition.")
				cur.isRef = cur.isRef || strings.HasPrefix(capture, "reference.")
			}
		}
	}
	if len(stack) > 0 {
		t.Fatalf("missing %q at end of query", stack[len(stack)-1].close)
	}
	return patterns
}

type scmInput string

func (in *scmInput) next() byte {
	c := (*in)[0]
	*in = (*in)[1:]
	return c
}

func (in *scmInput) skipLine() {
	_, rest, _ := strings.Cut(string(*in), "\n")
	*in = scmInput(rest)
}

func (in *scmInput) skipString(t *testing.T) {
	t.Helper()
	for len(*in) > 0 {
		switch in.next() {
		case '"':
			return
		case '\\':
			if len(*in) > 0 {
				in.next()
			}
		}
	}
	t.Fatal("unterminated string in query")
}

func (in *scmInput) ident(capture bool) string {
	s := strings.TrimLeft(string(*in), " \r\n\t")
	i := 0
	for i < len(s) && (isIdentByte(s[i]) || capture && s[i] == '.') {
		i++
	}
	*in = scmInput(s[i:])
	return s[:i]
}

func isIdentByte(b byte) bool {
	return b == '_' || b == '!' || b == '?' ||
		('a' <= b && b <= 'z') || ('A' <= b && b <= 'Z') || ('0' <= b && b <= '9')
}

// TestParseSCMSelfCheck pins the mini-parser on a representative snippet so
// ratchet failures are attributable to coverage, not parser drift.
func TestParseSCMSelfCheck(t *testing.T) {
	src := `
; comment with (parens)
(class_declaration name: (identifier) @name) @definition.class
(
  (comment)* @doc
  .
  (function_declaration name: (identifier) @name) @definition.function
  (#strip! @doc "^//\\s*")
)
(call_expression function: [(identifier) @name (parenthesized_expression (selector_expression field: (field_identifier) @name))]) @reference.call
(package_clause "package" (package_identifier) @name)
[(simple) (compound (nested))] @definition.type
`
	ps := parseSCM(t, src)
	if len(ps) != 5 {
		t.Fatalf("got %d patterns, want 5", len(ps))
	}
	var roots []string
	for n := range ps[1].rootTypes {
		roots = append(roots, n)
	}
	sort.Strings(roots)
	if strings.Join(roots, ",") != "comment,function_declaration" {
		t.Errorf("doc-wrapped pattern roots = %v", roots)
	}
	if !ps[0].isDef || ps[0].isRef {
		t.Errorf("pattern 0 classes = def:%v ref:%v", ps[0].isDef, ps[0].isRef)
	}
	if !ps[2].isRef || !ps[2].allTypes["parenthesized_expression"] {
		t.Errorf("pattern 2 = %+v", ps[2])
	}
	if !ps[4].isDef || !ps[4].rootTypes["simple"] || !ps[4].rootTypes["compound"] || ps[4].rootTypes["nested"] {
		t.Errorf("alternation split across patterns: %+v", ps[4])
	}
	if ps[3].isDef || ps[3].isRef {
		t.Errorf("captureless pattern misclassified: %+v", ps[3])
	}
}
