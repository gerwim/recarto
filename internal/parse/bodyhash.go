package parse

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// bodyHasher reuses one digest and buffer for a file. Buffering the small
// token tags avoids a heap allocation and a hash call per string or byte.
// The only writer is SHA-256, whose writes cannot fail.
type bodyHasher struct {
	digest hash.Hash
	buffer *bufio.Writer
}

// hashSymbolNodes computes a 64-bit (16 lowercase hex char) SHA-256 prefix
// over the symbol's syntax, excluding formatting and comments.
func (h *bodyHasher) hashSymbolNodes(lang string, nodes []*sitter.Node, src []byte) string {
	if h.digest == nil {
		h.digest = sha256.New()
		h.buffer = bufio.NewWriter(h.digest)
	} else {
		h.digest.Reset()
	}
	for _, n := range nodes {
		walkCode(h.buffer, lang, n, src)
	}
	_ = h.buffer.Flush()
	return hex.EncodeToString(h.digest.Sum(nil)[:8])
}

func walkCode(h *bufio.Writer, lang string, n *sitter.Node, src []byte) {
	if n == nil {
		return
	}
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
		walkLiteral(h, lang, n, src)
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
		walkCode(h, lang, n.Child(i), src)
	}
	_ = h.WriteByte('\x02')
}

func walkLiteral(h *bufio.Writer, lang string, n *sitter.Node, src []byte) {
	cursor := n.StartByte()
	var scan func(*sitter.Node)
	scan = func(cur *sitter.Node) {
		for i, count := uint(0), cur.ChildCount(); i < count; i++ {
			c := cur.Child(i)
			if isInterpolationExpr(lang, c.Kind()) {
				writeLitSlice(h, src[cursor:c.StartByte()])
				if isPythonDebugInterpolation(lang, c) {
					walkPythonDebugInterpolation(h, lang, c, src)
				} else {
					walkCode(h, lang, c, src)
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

func walkPythonDebugInterpolation(h *bufio.Writer, lang string, n *sitter.Node, src []byte) {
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
		walkLiteral(h, lang, fs, src)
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
