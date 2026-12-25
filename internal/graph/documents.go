package graph

import (
	"bytes"
	"iter"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/secretfilter"
	"github.com/gerwim/recarto/internal/terms"
)

// Natural-language search indexes a bounded vocabulary from the declaration
// and its adjacent documentation. These words support ranking
// without adding the full comment or function body to search responses.
const (
	maxDocBytes = 2048
	maxDocTerms = 64
)

func searchWords(s string, limit int) []string {
	return splitWords(terms.IndexWords(s), limit, terms.SingularAcronym)
}

func queryWords(s string, limit int) []string {
	return splitWords(terms.CodeWords(s), limit, terms.SingularAcronym)
}

func splitWords(parts iter.Seq2[int, string], limit int, normalize func(string) string) []string {
	return collectWords(nil, make(map[string]bool), parts, limit, normalize)
}

// A wordBuffer collects the distinct words of one field at a time.
// A search owns its buffer. The next call overwrites the returned slice.
type wordBuffer struct {
	words []string
	seen  map[string]bool
}

func (b *wordBuffer) search(s string, limit int) []string {
	if b.seen == nil {
		b.seen = make(map[string]bool)
	} else {
		clear(b.seen)
	}
	b.words = collectWords(b.words[:0], b.seen, terms.IndexWords(s), limit, terms.SingularAcronym)
	return b.words
}

func collectWords(words []string, seen map[string]bool, parts iter.Seq2[int, string], limit int, normalize func(string) string) []string {
	for _, raw := range parts {
		if normalize != nil {
			raw = normalize(raw)
		}
		word := strings.ToLower(raw)
		if len(word) < 2 || len(word) > 64 || seen[word] {
			continue
		}
		seen[word] = true
		words = append(words, word)
		if len(words) >= limit {
			return words
		}
	}
	return words
}

func declarationTerms(signature string) string {
	if i := strings.IndexAny(signature, "{=\"'`"); i >= 0 {
		signature = signature[:i]
	}
	return strings.Join(searchWords(signature, 20), " ")
}

func docTerms(src []byte, s *parse.Symbol, lang string) string {
	return documentationWords(symbolDocumentation(src, s, lang))
}

func symbolDocumentation(src []byte, s *parse.Symbol, lang string) []byte {
	if s.StartByte > s.EndByte || s.EndByte > uint(len(src)) {
		return nil
	}
	if s.DocStart >= s.StartByte && s.DocStart < s.DocEnd && s.DocEnd <= s.EndByte {
		return src[s.DocStart:s.DocEnd]
	}
	return precedingComment(src[:s.StartByte], lang)
}

func documentationWords(doc []byte) string {
	if len(doc) > maxDocBytes {
		// Never index a partial word from the truncation boundary.
		end := bytes.LastIndexAny(doc[:maxDocBytes], " \t\r\n")
		if end < 0 {
			return ""
		}
		doc = doc[:end]
	}
	if len(doc) == 0 || secretfilter.CheckText("documentation", string(doc)) != nil {
		return ""
	}
	return strings.Join(searchWords(string(doc), maxDocTerms), " ")
}

// Find the beginning before clipping the result. Long API comments
// usually put the summary first and examples and caveats at the end.
// Bound the walk even for one-line generated files.
func precedingComment(before []byte, lang string) []byte {
	const maxLookback = 64 << 10
	clipped := len(before) > maxLookback
	before = before[max(0, len(before)-maxLookback):]
	i := bytes.LastIndexByte(before, '\n')
	if i < 0 || len(bytes.TrimSpace(before[i+1:])) != 0 {
		return nil
	}
	before = bytes.TrimRight(before[:i], " \t\r")
	if open, close := commentDelimiters(lang); close != "" && bytes.HasSuffix(before, []byte(close)) {
		start := bytes.LastIndex(before, []byte(open))
		if start < 0 {
			return nil
		}
		line := bytes.LastIndexByte(before[:start], '\n') + 1
		if line == 0 && clipped || len(bytes.TrimSpace(before[line:start])) != 0 {
			return nil
		}
		return before[start:]
	}
	first := len(before)
	for first > 0 {
		start := bytes.LastIndexByte(before[:first], '\n') + 1
		if start == 0 && clipped {
			// A partial first line cannot establish a comment boundary.
			return nil
		}
		line := bytes.TrimSpace(before[start:first])
		if !isCommentLine(lang, line) {
			break
		}
		if start == 0 {
			return before
		}
		first = start - 1
	}
	return before[first:]
}

func isCommentLine(lang string, line []byte) bool {
	switch lang {
	case "bash", "elixir", "graphql", "julia", "powershell", "python", "r", "ruby":
		return len(line) > 0 && line[0] == '#'
	case "erlang":
		return len(line) > 0 && line[0] == '%'
	case "haskell", "lua", "sql":
		return bytes.HasPrefix(line, []byte("--"))
	case "php", "hcl":
		if len(line) > 0 && line[0] == '#' {
			return true
		}
	}
	return bytes.HasPrefix(line, []byte("//"))
}

func commentDelimiters(lang string) (string, string) {
	switch lang {
	case "fsharp", "ocaml":
		return "(*", "*)"
	case "haskell":
		return "{-", "-}"
	case "julia":
		return "#=", "=#"
	case "lua":
		return "--[[", "]]"
	case "powershell":
		return "<#", "#>"
	case "bash", "elixir", "erlang", "graphql", "python", "r", "ruby", "zig":
		return "", ""
	}
	return "/*", "*/"
}
