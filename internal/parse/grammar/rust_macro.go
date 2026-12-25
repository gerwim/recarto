package grammar

import (
	"bytes"
	"regexp"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

var rustMacroHeader = regexp.MustCompile(`\b(?:pub(?:\s*\([\w:\s#]+\))?\s+)?(macro)\s+(?:r#)?[\p{L}_][\p{L}\p{N}_]*\s*([({])`)

// The grammar understands macro_rules! and invocations, but not the newer
// declarative macro syntax. Let it parse the name, matcher and expansion
// as one token tree. For example, "pub macro a($x:expr) { $x }" becomes
// "m!{       a($x:expr)   $x }". All tokens retain their byte positions.
// The original source has no opening brace at the token tree's start,
// which lets extraction distinguish this declaration from a real call.
func maskRustMacros(root *sitter.Node, src []byte) []byte {
	if !bytes.Contains(src, []byte("macro")) {
		return nil
	}
	var masked []byte
	for _, loc := range rustMacroHeader.FindAllSubmatchIndex(src, -1) {
		start, keyword := loc[0], loc[2]
		if start > 0 && src[start-1] == '#' || !rustCodeAt(root, uint(keyword), uint(loc[3])) {
			continue
		}
		body := rustMacroBody(src, loc[4])
		if body < 0 {
			continue
		}
		if masked == nil {
			masked = bytes.Clone(src)
		}
		copy(masked[keyword:], "     ")
		copy(masked[start:], "m!{")
		masked[body] = ' '
	}
	return masked
}

// An optional matcher can contain nested repetitions. Leave ambiguous
// delimiters in literals, comments and incomplete matchers to the grammar.
func rustMacroBody(src []byte, open int) int {
	if src[open] == '{' {
		return open
	}
	depth := 1
	for i := open + 1; i < len(src) && i-open <= 4096; i++ {
		switch src[i] {
		case '"', '\'', '/':
			return -1
		case '(':
			depth++
		case ')':
			depth--
			if depth != 0 {
				continue
			}
			rest := bytes.TrimLeft(src[i+1:], " \t\r\n")
			if len(rest) > 0 && rest[0] == '{' {
				return len(src) - len(rest)
			}
			return -1
		}
	}
	return -1
}
