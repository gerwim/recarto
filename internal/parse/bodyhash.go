package parse

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

// hashSymbolNodes computes a 64-bit (16 lowercase hex char) semantics-preserving
// hash over the symbol's tree-sitter CST node(s).
func hashSymbolNodes(lang string, nodes []*sitter.Node, src []byte) string {
	h := sha256.New()
	for _, n := range nodes {
		walkCode(h, lang, n, src)
	}
	return hex.EncodeToString(h.Sum(nil)[:8])
}

func walkCode(h hash.Hash, lang string, n *sitter.Node, src []byte) {
	if n == nil || isIgnoredNode(lang, n.Kind()) {
		return
	}
	kind := n.Kind()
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
		_, _ = h.Write([]byte{'\x02'})
		return
	}
	if n.ChildCount() == 0 {
		b := src[n.StartByte():n.EndByte()]
		if !n.IsNamed() && (len(b) == 0 || isASCIIWhitespaceOnly(b)) {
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
	for i := uint(0); i < n.ChildCount(); i++ {
		walkCode(h, lang, n.Child(i), src)
	}
	_, _ = h.Write([]byte{'\x02'})
}

func walkLiteral(h hash.Hash, lang string, n *sitter.Node, src []byte) {
	cursor := n.StartByte()
	var scan func(*sitter.Node)
	scan = func(cur *sitter.Node) {
		for i := uint(0); i < cur.ChildCount(); i++ {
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

func walkPythonDebugInterpolation(h hash.Hash, lang string, n *sitter.Node, src []byte) {
	writeTag(h, "\x01L:", "debug_interpolation")
	var fs *sitter.Node
	for i := uint(0); i < n.ChildCount(); i++ {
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
	_, _ = h.Write([]byte{'\x02'})
}

func isPythonDebugInterpolation(lang string, n *sitter.Node) bool {
	if lang != "python" {
		return false
	}
	k := n.Kind()
	if k != "interpolation" && k != "format_expression" {
		return false
	}
	for i := uint(0); i < n.ChildCount(); i++ {
		if c := n.Child(i); c != nil && c.Kind() == "=" {
			return true
		}
	}
	return false
}

func isIgnoredNode(lang, kind string) bool {
	switch kind {
	case "comment", "line_comment", "block_comment", "html_comment":
		return true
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
	}
	return false
}

func isInterpolationExpr(lang, kind string) bool {
	switch lang {
	case "typescript", "tsx", "javascript":
		return kind == "template_substitution"
	case "csharp":
		return kind == "interpolation"
	case "python":
		return kind == "interpolation" || kind == "format_expression"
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

func writeTag(h hash.Hash, prefix, kind string) {
	_, _ = h.Write([]byte(prefix))
	_, _ = h.Write([]byte(kind))
	_, _ = h.Write([]byte{'\x00'})
}

func writeLitSlice(h hash.Hash, b []byte) {
	_, _ = h.Write([]byte{'\x04'})
	writeLenBytes(h, normalizeCRLF(b))
}

func writeLenBytes(h hash.Hash, b []byte) {
	var lenBuf [8]byte
	binary.LittleEndian.PutUint64(lenBuf[:], uint64(len(b)))
	_, _ = h.Write(lenBuf[:])
	_, _ = h.Write(b)
}
