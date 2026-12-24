package grammar

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"unicode/utf8"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Parse returns the tree and the grammar that accepted it. The caller owns
// the tree. Plain .h is ambiguous. Prefer C, retry ambiguous headers as
// C++ or Objective-C. A complete template can identify a C++ header
// even if unexpanded macros elsewhere prevent a clean parse.
func Parse(id, path string, src []byte, ranges ...sitter.Range) (*sitter.Tree, string, error) {
	flow := len(ranges) == 0 && flowFile(id, src)
	if flow {
		id = "tsx"
	}
	tree, lang, err := parseSource(id, path, parserBytes(src), ranges)
	if flow && err == nil && tree.RootNode().HasError() {
		if prepared := flowTypes(src); prepared != nil {
			retry, _, e := parseSource(id, path, parserBytes(prepared), ranges)
			if e == nil {
				tree.Close()
				tree = retry
			}
		}
	}
	if err != nil {
		return nil, lang, fmt.Errorf("parse %q (%s): %w", path, lang, err)
	}
	return tree, lang, nil
}

func parseSource(id, path string, src []byte, ranges []sitter.Range) (*sitter.Tree, string, error) {
	tree, err := parse(id, src, ranges)
	if len(ranges) == 0 && errors.Is(err, errParseLimit) {
		tree, err = recoverIncomplete(id, src, err)
	}
	if err != nil {
		return nil, id, err
	}
	if id == "fsharp" && bytes.Contains(src, []byte("//")) {
		if masked := fsharpTypeComments(tree, src); masked != nil {
			retry, err := parse(id, masked, ranges)
			if err != nil {
				tree.Close()
				return nil, id, err
			}
			if !retry.RootNode().HasError() || tree.RootNode().HasError() {
				tree.Close()
				return retry, id, nil
			}
			retry.Close()
		}
	}
	if id == "go" && len(ranges) == 0 && tree.RootNode().HasError() {
		if retry := retryGoValues(src); retry != nil {
			tree.Close()
			return retry, id, nil
		}
	}
	if id == "rust" && tree.RootNode().HasError() {
		return recoverRust(tree, src, ranges), id, nil
	}
	if (id == "c" || id == "cpp") && tree.RootNode().HasError() {
		tree = recoverLoopMacro(tree, id, src, ranges)
	}
	if id == "kotlin" && tree.RootNode().HasError() {
		recovered, err := recoverKotlin(tree, src, ranges)
		return recovered, id, err
	}
	if id != "c" || filepath.Ext(path) != ".h" || !ambiguousHeader(tree, src) {
		return tree, id, nil
	}
	// A comment may mention @interface in a C++ header. Let the grammars
	// decide, using @ only to skip an unnecessary Objective-C parse.
	for _, alternate := range []string{"cpp", "objc"} {
		if alternate == "objc" && !bytes.ContainsRune(src, '@') {
			break
		}
		header, err := parse(alternate, src, ranges)
		if err != nil {
			tree.Close()
			return nil, alternate, err
		}
		if !header.RootNode().HasError() {
			tree.Close()
			return header, alternate, nil
		}
		if alternate == "cpp" && preferTemplateHeader(tree, header, src) {
			// A later clean Objective-C parse still takes precedence.
			tree.Close()
			tree, id = header, alternate
			continue
		}
		header.Close()
	}
	return tree, id, nil
}

// A partial save can split a UTF-8 code point. Some external scanners
// cannot recover from malformed byte sequences. Give the parser a space
// for each invalid byte so every node still points into the original file.
// Valid source takes the allocation-free fast path.
func parserBytes(src []byte) []byte {
	if utf8.Valid(src) {
		return src
	}
	out := bytes.Clone(src)
	for i := 0; i < len(src); {
		r, size := utf8.DecodeRune(src[i:])
		if r == utf8.RuneError && size == 1 {
			out[i] = ' '
		}
		i += size
	}
	return out
}

// C accepts some C++ definitions as old-style functions whose return
// type is literally "class" or "namespace". Check the parsed type field
// to avoid switching grammars on comments, strings and variable names.
func ambiguousHeader(tree *sitter.Tree, src []byte) bool {
	if tree.RootNode().HasError() {
		return true
	}
	if !bytes.Contains(src, []byte("class")) && !bytes.Contains(src, []byte("namespace")) {
		return false
	}
	c := tree.Walk()
	defer c.Close()
	for {
		n := c.Node()
		if n.Kind() == "function_definition" || n.Kind() == "declaration" {
			if typ := n.ChildByFieldName("type"); typ != nil {
				switch typ.Utf8Text(src) {
				case "class", "namespace":
					return true
				}
			}
		}
		if c.GotoFirstChild() {
			continue
		}
		for !c.GotoNextSibling() {
			if !c.GotoParent() {
				return false
			}
		}
	}
}

var errParseLimit = errors.New("tree-sitter exceeded the parse limit")

func parse(id string, src []byte, ranges []sitter.Range) (*sitter.Tree, error) {
	// Error recovery can stop advancing after EOF without ever requesting
	// more input. Bound native parser work separately from read retries.
	// Allow one second plus about eight seconds per MiB, up to 30 seconds.
	// go-tree-sitter v0.25 leaks the handle for a non-nil ParseOptions
	// callback. Use its native timeout until the binding releases that handle.
	budget := min(uint64(30_000_000), 1_000_000+8*uint64(len(src)))
	return parseLimited(id, src, ranges, budget)
}

// DeclarationSource provides the syntax needed to parse a declaration
// alone. The prefix has no line breaks. Subtract its byte length when
// mapping a range back to the original fragment.
func DeclarationSource(id, kind string, fragment []byte) ([]byte, int) {
	if kind == "method" && (id == "javascript" || id == "typescript" || id == "tsx") {
		// A method at the top level is a syntax error. Both object and
		// class methods can be read in a class body.
		const prefix = "class C {"
		src := make([]byte, 0, len(prefix)+len(fragment)+2)
		src = append(src, prefix...)
		src = append(src, fragment...)
		return append(src, '\n', '}'), len(prefix)
	}
	return fragment, 0
}

// ParseSourceRange picks a fragment's grammar from the whole file.
// A fragment alone can lack the language pragma before an annotation.
func ParseSourceRange(id string, file, fragment []byte) *sitter.Tree {
	if flowFile(id, file) {
		id = "tsx"
		if typed := flowTypes(fragment); typed != nil {
			fragment = typed
		}
	}
	return ParseFragment(id, fragment)
}

// ParseFragment makes one best-effort attempt to parse a source range on
// the interactive path. Skip indexing recovery passes and cap the native
// parser time. The caller owns a non-nil tree.
func ParseFragment(id string, src []byte) *sitter.Tree {
	const maxMicros = 15_000
	tree, _ := parseLimited(id, parserBytes(src), nil, maxMicros)
	return tree
}

func parseLimited(id string, src []byte, ranges []sitter.Range, budget uint64) (*sitter.Tree, error) {
	lang := Lookup(id)
	if lang == nil {
		return nil, fmt.Errorf("parse: unsupported language %q", id)
	}
	p := sitter.NewParser()
	defer p.Close()
	if err := p.SetLanguage(lang); err != nil {
		return nil, fmt.Errorf("parse: set %s language: %w", id, err)
	}
	if len(ranges) > 0 {
		if err := p.SetIncludedRanges(ranges); err != nil {
			return nil, fmt.Errorf("parse: set %s source ranges: %w", id, err)
		}
	}
	p.SetTimeoutMicros(budget) //nolint:staticcheck // See binding lifetime above.
	// The Go binding copies and retains each returned chunk in C until
	// parsing finishes. A lexer seeking backwards can otherwise copy the
	// whole remaining file on every read. Tree-sitter requests a new chunk
	// at the codepoint's start if a UTF-8 sequence straddles the boundary.
	input := sourceInput{src: src, furthest: -1}
	tree := p.ParseWithOptions(input.read, nil, nil)
	if input.stalled {
		// Never publish a truncated graph as a complete index.
		if tree != nil {
			tree.Close()
		}
		return nil, fmt.Errorf("%w: stopped advancing near byte %d", errParseLimit, input.furthest)
	}
	if tree == nil {
		return nil, fmt.Errorf("%w: time budget exhausted", errParseLimit)
	}
	return tree, nil
}

const (
	inputChunkSize = 32 * 1024
	// A repeated read usually asks for a column on the same line. Keep
	// these copies small, especially for indentation-sensitive grammars.
	revisitChunkSize = 512
	// The Go binding retains every copy until the parser returns. Bound
	// retries without forward progress by the memory they can consume.
	maxReadRetries = (16 << 20) / revisitChunkSize
)

type sourceInput struct {
	src               []byte
	furthest, retries int
	stalled           bool
}

func (in *sourceInput) read(offset int, _ sitter.Point) []byte {
	size := inputChunkSize
	if offset > in.furthest {
		in.furthest, in.retries = offset, 0
	} else {
		size = revisitChunkSize
		in.retries++
		// A scanner may look all the way to EOF before retrying from
		// successively later tokens. Allow several reads per byte, but
		// stop short loops in small drafts well before the native timeout.
		if in.retries > min(maxReadRetries, 4096+8*in.furthest) {
			in.stalled = true
		}
	}
	if in.stalled || offset >= len(in.src) {
		return nil
	}
	return in.src[offset:min(offset+size, len(in.src))]
}
