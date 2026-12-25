package grammar

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"time"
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
		if id == "cpp" {
			tree = recoverCppMacros(tree, src, ranges, true)
		}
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
		if alternate == "cpp" && tree.RootNode().HasError() {
			// A recovered class may expose more errors inside its
			// methods. Keep an existing preference for C++ in that case.
			preferred := preferTemplateHeader(tree, header, src)
			original := header
			// A damaged namespace alone must not change a C header's language.
			header = recoverCppMacros(header, src, ranges, preferred)
			if preferred || (header != original && preferTemplateHeader(tree, header, src)) {
				// A later clean Objective-C parse still takes precedence.
				tree.Close()
				tree, id = header, alternate
				continue
			}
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

const (
	minParseMicros uint64 = 1_000_000
	maxParseMicros uint64 = 30_000_000
)

func parse(id string, src []byte, ranges []sitter.Range) (*sitter.Tree, error) {
	// Error recovery can stop advancing after EOF without ever requesting
	// more input. Bound native parser work separately from read retries.
	// Allow one second plus about eight seconds per MiB, up to 30 seconds.
	// go-tree-sitter v0.25 leaks the handle for a non-nil ParseOptions
	// callback. Use its native timeout until the binding releases that handle.
	budget := min(maxParseMicros, minParseMicros+8*uint64(len(src)))
	return parseLimited(id, src, ranges, budget)
}

// DeclarationSource provides the syntax needed to parse a declaration
// alone. The prefix has no line breaks. Subtract its byte length when
// mapping a range back to the original fragment.
func DeclarationSource(id, kind string, fragment []byte) ([]byte, int) {
	var prefix, suffix string
	switch {
	case id == "php" && kind == "function":
		// The PHP grammar treats text before the opening tag as HTML.
		prefix = "<?php "
	case id == "php" && kind == "method":
		prefix, suffix = "<?php class C {", "\n}"
	case kind == "method" && (id == "javascript" || id == "typescript" || id == "tsx"):
		// A method at the top level is a syntax error. Both object and
		// class methods can be read in a class body.
		prefix, suffix = "class C {", "\n}"
	default:
		return fragment, 0
	}
	src := make([]byte, 0, len(prefix)+len(fragment)+len(suffix))
	src = append(src, prefix...)
	src = append(src, fragment...)
	return append(src, suffix...), len(prefix)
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
	// The Go binding copies and retains each returned chunk in C until
	// parsing finishes. A lexer seeking backwards can otherwise copy the
	// whole remaining file on every read. Tree-sitter requests a new chunk
	// at the codepoint's start if a UTF-8 sequence straddles the boundary.
	input := sourceInput{src: src, furthest: -1}
	tree := parseInput(p, &input, budget)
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

// Native timeouts use wall time. If the entire process received less
// than half that much CPU time, the parser spent most of its time off
// CPU. Resume the same parse with its remaining budget and read guards.
// Fragment lookups retain their original deadline.
func parseInput(p *sitter.Parser, input *sourceInput, budget uint64) *sitter.Tree {
	var started time.Time
	var cpu uint64
	if budget >= minParseMicros && budget < maxParseMicros {
		cpu, started = processMicros(), time.Now()
	}
	limit := budget
	for attempt := 0; ; attempt++ {
		p.SetTimeoutMicros(limit) //nolint:staticcheck // See binding lifetime above.
		tree := p.ParseWithOptions(input.read, nil, nil)
		if tree != nil || cpu == 0 || input.stalled || attempt == 4 {
			return tree
		}
		limit = resumeMicros(budget, cpu, processMicros(), time.Since(started))
		if limit == 0 {
			return nil
		}
	}
}

// Other work in the process can only reduce the time available here.
// Stop on clock errors, CPU exhaustion or the absolute wall limit.
func resumeMicros(budget, before, after uint64, elapsed time.Duration) uint64 {
	if before == 0 || after <= before || elapsed < time.Duration(budget)*time.Microsecond {
		return 0
	}
	used, wall := after-before, uint64(elapsed.Microseconds())
	if used >= budget || wall >= maxParseMicros || used >= wall/2 {
		return 0
	}
	return min(budget-used, maxParseMicros-wall)
}

const (
	inputChunkSize = 32 * 1024
	// A repeated read usually asks for a column on the same line. Keep
	// these copies small, especially for indentation-sensitive grammars.
	revisitChunkSize = 512
	// The Go binding retains every copy until the parser returns. Limit
	// the bytes copied and separately bound the number of callbacks,
	// including empty probes at EOF.
	maxRevisitBytes = 16 << 20
	maxReadRetries  = 64 << 10
)

type sourceInput struct {
	src          []byte
	furthest     int
	retries      int
	revisitBytes int
	stalled      bool
}

func (in *sourceInput) read(offset int, _ sitter.Point) []byte {
	size := min(inputChunkSize, max(0, len(in.src)-offset))
	if offset > in.furthest {
		in.furthest, in.retries, in.revisitBytes = offset, 0, 0
	} else {
		size = min(size, revisitChunkSize)
		in.retries++
		in.revisitBytes += size
		// A scanner may look all the way to EOF before retrying from
		// successively later tokens. Allow several reads per byte, but
		// stop short loops in small drafts well before the native timeout.
		if in.revisitBytes > maxRevisitBytes || in.retries > min(maxReadRetries, 4096+8*in.furthest) {
			in.stalled = true
		}
	}
	if in.stalled || size == 0 {
		return nil
	}
	return in.src[offset : offset+size]
}
