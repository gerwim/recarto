package graph

import (
	"bytes"
	"strings"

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
	var words []string
	seen := make(map[string]bool)
	for _, raw := range terms.Words(s) {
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

func docTerms(src []byte, start, end uint, lang string) string {
	if start > end || end > uint(len(src)) {
		return ""
	}
	doc := precedingComment(src[:start])
	if lang == "python" {
		if s := pythonDocstring(src[start:end]); len(s) > 0 {
			doc = s
		}
	}
	if len(doc) == 0 || secretfilter.CheckText("documentation", string(doc)) != nil {
		return ""
	}
	return strings.Join(searchWords(string(doc), maxDocTerms), " ")
}

func precedingComment(before []byte) []byte {
	// Limit the backwards scan even when a generated file is one long line.
	before = before[max(0, len(before)-maxDocBytes):]
	i := bytes.LastIndexByte(before, '\n')
	if i < 0 || len(bytes.TrimSpace(before[i+1:])) != 0 {
		return nil
	}
	before = bytes.TrimRight(before[:i], " \t\r")
	if bytes.HasSuffix(before, []byte("*/")) {
		if start := bytes.LastIndex(before, []byte("/*")); start >= 0 {
			return before[start:]
		}
		return nil
	}
	first := len(before)
	for first > 0 {
		start := bytes.LastIndexByte(before[:first], '\n') + 1
		line := bytes.TrimSpace(before[start:first])
		if !bytes.HasPrefix(line, []byte("//")) && !bytes.HasPrefix(line, []byte("#")) &&
			!bytes.HasPrefix(line, []byte("--")) {
			break
		}
		if start == 0 {
			return before
		}
		first = start - 1
	}
	return before[first:]
}

func pythonDocstring(decl []byte) []byte {
	decl = decl[:min(len(decl), maxDocBytes)]
	// The first statement of a class or function can be a docstring.
	// Skip a multiline header but never scan past another statement.
	for len(decl) > 0 {
		line, rest, ok := bytes.Cut(decl, []byte("\n"))
		if !ok {
			return nil
		}
		decl = rest
		if bytes.HasSuffix(bytes.TrimSpace(line), []byte(":")) {
			break
		}
	}
	decl = bytes.TrimSpace(decl)
	for _, quote := range []string{"\"\"\"", "'''"} {
		if bytes.HasPrefix(decl, []byte(quote)) {
			content, _, _ := bytes.Cut(decl[len(quote):], []byte(quote))
			return content
		}
	}
	return nil
}
