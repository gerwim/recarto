package parse

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"
	"io"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// Hash every declaration's syntax without formatting or comments. A
// declaration can contain several more (a class and its methods). Capture
// the bytes of a nested declaration during the enclosing walk and feed
// them to both digests. The SHA-256 input for each stays identical to
// walking its own declaration in isolation.
type bodyHasher struct {
	lang    string
	src     []byte
	symbols []Symbol
	nested  map[uintptr]int
}

// Siblings share one writer. Each depth has its own digest and forwards
// the same bytes to the parent in source order.
type bodyWriter struct {
	*bodyHasher
	buffer *bufio.Writer
	digest hash.Hash
	child  *bodyWriter
}

func (h *bodyHasher) writer(parent *bufio.Writer) *bodyWriter {
	d := sha256.New()
	var dst io.Writer = d
	if parent != nil {
		dst = io.MultiWriter(d, parent)
	}
	return &bodyWriter{bodyHasher: h, digest: d, buffer: bufio.NewWriter(dst)}
}

func (f *extraction) hashBodies() {
	if len(f.bodies) == 0 {
		return
	}
	h := bodyHasher{lang: f.Language, src: f.src, symbols: f.Symbols}
	var end uint
	for i, nodes := range f.bodies {
		// Only a single node can be reused inside an enclosing walk.
		// Multipart declarations can skip intervening siblings. The
		// range check avoids a lookup table in files with flat scopes.
		if s := f.Symbols[i]; s.EndByte > end {
			end = s.EndByte
		} else if len(nodes) == 1 {
			if h.nested == nil {
				h.nested = make(map[uintptr]int)
			}
			h.nested[nodes[0].Id()] = i
		}
	}
	w := h.writer(nil)
	for i, nodes := range f.bodies {
		if h.symbols[i].BodyHash != "" {
			continue
		}
		if len(nodes) == 1 {
			delete(h.nested, nodes[0].Id())
		}
		w.hash(i, nodes)
	}
}

func (w *bodyWriter) hash(index int, nodes []sitter.Node) {
	w.digest.Reset()
	for i := range nodes {
		w.walkCode(&nodes[i])
	}
	_ = w.buffer.Flush()
	w.symbols[index].BodyHash = hex.EncodeToString(w.digest.Sum(nil)[:8])
}

func (w *bodyWriter) walkCode(n *sitter.Node) {
	if n == nil {
		return
	}
	if len(w.nested) > 0 {
		if i, ok := w.nested[n.Id()]; ok {
			delete(w.nested, n.Id())
			if w.child == nil {
				w.child = w.writer(w.buffer)
			}
			w.child.hash(i, []sitter.Node{*n})
			return
		}
	}
	h, lang, src := w.buffer, w.lang, w.src
	kind := n.Kind()
	if lang == "rust" && kind == "block_comment" {
		if word := recoveredRustKeyword(n, src); word != "" {
			writeTag(h, "\x03", word)
			writeLenBytes(h, []byte(word))
		}
		return
	}
	if isIgnoredNode(lang, kind) {
		return
	}
	if kind == "jsx_text" {
		b := src[n.StartByte():n.EndByte()]
		// Inter-tag line-break/indentation whitespace is discarded by JSX compilers;
		// same-line whitespace and text containing non-whitespace remain meaningful.
		if isASCIIWhitespaceOnly(b) && bytes.ContainsAny(b, "\r\n") {
			return
		}
		writeLitSlice(h, b)
		return
	}
	if isLiteralContainer(lang, kind) {
		writeTag(h, "\x01L:", kind)
		w.literal(n)
		_ = h.WriteByte('\x02')
		return
	}
	count := n.ChildCount()
	if count == 0 {
		b := src[n.StartByte():n.EndByte()]
		if isASCIIWhitespaceOnly(b) && !n.IsNamed() {
			return
		}
		// tree-sitter-c-sharp's external scanner advances (rather than skips)
		// over whitespace before `}` in interpolation_brace.
		if lang == "csharp" && kind == "interpolation_brace" {
			b = bytes.TrimSpace(b)
		}
		writeTag(h, "\x03", kind)
		writeLenBytes(h, normalizeCRLF(b))
		return
	}
	writeTag(h, "\x01", kind)
	for i := uint(0); i < count; i++ {
		w.walkCode(n.Child(i))
	}
	_ = h.WriteByte('\x02')
}

func (w *bodyWriter) literal(n *sitter.Node) {
	h, lang, src := w.buffer, w.lang, w.src
	cursor := n.StartByte()
	var scan func(*sitter.Node)
	scan = func(cur *sitter.Node) {
		for i, count := uint(0), cur.ChildCount(); i < count; i++ {
			c := cur.Child(i)
			if isInterpolationExpr(lang, c.Kind()) {
				writeLitSlice(h, src[cursor:c.StartByte()])
				if isPythonDebugInterpolation(lang, c) {
					w.debugInterpolation(c)
				} else {
					w.walkCode(c)
				}
				cursor = c.EndByte()
				continue
			}
			if c.ChildCount() > 0 {
				scan(c)
			}
		}
	}
	scan(n)
	writeLitSlice(h, src[cursor:n.EndByte()])
}

func (w *bodyWriter) debugInterpolation(n *sitter.Node) {
	h, src := w.buffer, w.src
	writeTag(h, "\x01L:", "debug_interpolation")
	var fs *sitter.Node
	for i, count := uint(0), n.ChildCount(); i < count; i++ {
		if c := n.Child(i); c != nil && c.Kind() == "format_specifier" {
			fs = c
			break
		}
	}
	if fs != nil {
		writeLitSlice(h, src[n.StartByte():fs.StartByte()])
		w.literal(fs)
		writeLitSlice(h, src[fs.EndByte():n.EndByte()])
	} else {
		writeLitSlice(h, src[n.StartByte():n.EndByte()])
	}
	_ = h.WriteByte('\x02')
}

func isPythonDebugInterpolation(lang string, n *sitter.Node) bool {
	if lang != "python" {
		return false
	}
	k := n.Kind()
	if k != "interpolation" && k != "format_expression" {
		return false
	}
	for i, count := uint(0), n.ChildCount(); i < count; i++ {
		if c := n.Child(i); c != nil && c.Kind() == "=" {
			return true
		}
	}
	return false
}

func isIgnoredNode(lang, kind string) bool {
	switch kind {
	case "comment", "line_comment", "block_comment", "html_comment", "multiline_comment", "documentation_comment":
		return true
	case "marginalia":
		return lang == "sql"
	case "line_continuation":
		return lang == "python"
	default:
		return false
	}
}

func isLiteralContainer(lang, kind string) bool {
	switch lang {
	case "go":
		switch kind {
		case "interpreted_string_literal", "raw_string_literal", "rune_literal":
			return true
		}
	case "csharp":
		switch kind {
		case "string_literal", "verbatim_string_literal", "raw_string_literal", "character_literal",
			"interpolated_string_expression", "interpolated_verbatim_string_expression",
			"interpolated_raw_string_expression", "interpolation_format_clause":
			return true
		}
	case "typescript", "tsx", "javascript":
		switch kind {
		case "string", "template_string", "regex":
			return true
		}
	case "rust":
		switch kind {
		case "string_literal", "raw_string_literal", "char_literal",
			"byte_string_literal", "raw_byte_string_literal",
			"c_string_literal", "raw_c_string_literal", "byte_literal":
			return true
		}
	case "python":
		switch kind {
		case "string", "format_specifier":
			return true
		}
	case "c", "cpp", "objc", "java", "kotlin", "dart", "julia":
		switch kind {
		case "string_literal", "multiline_string_literal", "raw_string_literal", "char_literal", "character_literal":
			return true
		}
	case "swift":
		switch kind {
		case "line_string_literal", "multi_line_string_literal", "raw_string_literal":
			return true
		}
	case "fsharp":
		switch kind {
		case "string", "triple_quoted_string", "verbatim_string", "format_string", "format_triple_quoted_string":
			return true
		}
	case "erlang":
		switch kind {
		case "string", "atom", "char":
			return true
		}
	case "ocaml":
		switch kind {
		case "string", "quoted_string", "character":
			return true
		}
	case "proto", "graphql":
		return kind == "string" || kind == "string_value"
	case "hcl":
		switch kind {
		case "string_lit", "quoted_template", "heredoc_template":
			return true
		}
	case "powershell":
		return kind == "string_literal"
	case "bash", "elixir", "haskell", "lua", "php", "r", "ruby", "scala", "zig":
		switch kind {
		case "string", "multiline_string", "interpolated_string", "encapsed_string", "heredoc_body", "raw_string", "ansi_c_string":
			return true
		}
	}
	return false
}

func isInterpolationExpr(lang, kind string) bool {
	switch lang {
	case "typescript", "tsx", "javascript", "dart":
		return kind == "template_substitution"
	case "csharp", "elixir", "kotlin", "ruby", "scala":
		return kind == "interpolation"
	case "python":
		return kind == "interpolation" || kind == "format_expression"
	case "swift":
		return kind == "interpolated_expression"
	case "fsharp":
		return kind == "format_string_eval"
	case "julia":
		return kind == "string_interpolation"
	case "hcl":
		return kind == "template_interpolation"
	case "bash":
		return kind == "command_substitution" || kind == "arithmetic_expansion"
	}
	return false
}

func isASCIIWhitespaceOnly(b []byte) bool {
	for _, c := range b {
		switch c {
		case ' ', '\t', '\r', '\n', '\v', '\f':
		default:
			return false
		}
	}
	return true
}

func normalizeCRLF(b []byte) []byte {
	if !bytes.Contains(b, []byte("\r\n")) {
		return b
	}
	return bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
}

func writeTag(h *bufio.Writer, prefix, kind string) {
	_, _ = h.WriteString(prefix)
	_, _ = h.WriteString(kind)
	_ = h.WriteByte('\x00')
}

func writeLitSlice(h *bufio.Writer, b []byte) {
	_ = h.WriteByte('\x04')
	writeLenBytes(h, normalizeCRLF(b))
}

func writeLenBytes(h *bufio.Writer, b []byte) {
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(b)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(b)
}
