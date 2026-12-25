package grammar

import (
	"bytes"
	"regexp"
)

// Flow files are JavaScript. Reuse the TSX grammar for their annotated
// declarations and JSX, but only on an explicit leading pragma.
func flowFile(id string, src []byte) bool {
	if id != "javascript" {
		return false
	}
	prefix := src[:min(len(src), 8192)]
	if !bytes.Contains(prefix, []byte("@flow")) {
		return false
	}
	prefix = bytes.TrimPrefix(prefix, []byte("\xef\xbb\xbf"))
	for len(prefix) > 0 {
		prefix = bytes.TrimLeft(prefix, " \t\r\n")
		var comment []byte
		switch {
		case bytes.HasPrefix(prefix, []byte("#!")):
			_, prefix, _ = bytes.Cut(prefix, []byte("\n"))
			continue
		case bytes.HasPrefix(prefix, []byte("//")):
			comment, prefix, _ = bytes.Cut(prefix[2:], []byte("\n"))
		case bytes.HasPrefix(prefix, []byte("/*")):
			var ok bool
			comment, prefix, ok = bytes.Cut(prefix[2:], []byte("*/"))
			if !ok {
				return false
			}
		default:
			return false
		}
		for _, w := range bytes.Fields(comment) {
			switch string(w) {
			case "@flow":
				return true
			case "@noflow":
				return false
			}
		}
	}
	return false
}

// One unparenthesized function type can put the rest of the file inside
// an error node. Supply a parse-only () in the space occupied by its
// argument. Every line and byte offset still addresses the original
// source. Restrict recovery to a type annotation or a type alias.
var flowArrowType = regexp.MustCompile(`(?m)(?::|\btype[ \t]+[A-Za-z0-9_$]+(?:<[^>\n]+>)?[ \t]*=)[ \t]*\(?[ \t]*([A-Za-z_$][A-Za-z0-9_$]*[ \t]+)=>`)

func flowTypes(src []byte) []byte {
	var out []byte
	for _, m := range flowArrowType.FindAllSubmatchIndex(src, -1) {
		if out == nil {
			out = bytes.Clone(src)
		}
		param := out[m[2]:m[3]]
		copy(param, "()")
		for i := 2; i < len(param); i++ {
			param[i] = ' '
		}
	}
	return out
}
