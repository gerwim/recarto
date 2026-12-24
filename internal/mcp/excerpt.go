package mcp

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/gerwim/recarto/internal/terms"
)

const (
	previewBytes  = 220
	excerptMarker = "… "
)

func taskPreview(text string) string {
	if len(text) > previewBytes {
		return bytePrefix(text, previewBytes) + "…"
	}
	return text
}

// Show the matching passage of a long note. An initial ellipsis marks
// omitted context. Tasks with only semantic or structural evidence still
// see the opening lines.
func taskExcerpt(text, hint string) string {
	if len(text) <= previewBytes {
		return text
	}
	return taskPreviewAt(text, passage(text, hint, previewBytes))
}

func taskPreviewAt(text, fragment string) string {
	if len(fragment) < len(text) {
		// Avoid copying the whole suffix when only its preview is needed.
		rest := previewBytes - len(excerptMarker)
		if len(fragment) > rest {
			return excerptMarker + bytePrefix(fragment, rest) + "…"
		}
		return excerptMarker + fragment
	}
	return taskPreview(text)
}

// JSON escapes can make equally long passages cost different amounts.
// Compute the available space with the real envelope and recheck after
// moving the start. Keep a prefix for very small budgets.
func fitMemory(text, hint string, maxBytes int, fits func(string) bool) string {
	prefix := fitText(text, maxBytes, fits)
	if snippet := passage(text, hint, len(prefix)); len(snippet) < len(text) {
		if fitted := fitText(snippet, maxBytes, func(part string) bool { return fits(excerptMarker + part) }); fitted != "" {
			return excerptMarker + fitted
		}
	}
	return prefix
}

func passage(text, hint string, width int) string {
	if len(text) <= width || hint == "" || width < 32 {
		return text
	}
	width -= len(excerptMarker)
	lo, hi := bestTerms(text, hint, width*2/3)
	return matchingPassage(text, width, lo, hi)
}

func lastSentenceBreak(before string) int {
	last := strings.LastIndexAny(before, "\r\n")
	for _, end := range []string{". ", "! ", "? "} {
		last = max(last, strings.LastIndex(before, end))
	}
	return last
}

func matchingPassage(text string, width, lo, hi int) string {
	if hi <= width/2 {
		return text
	}

	// Start at a full sentence or paragraph when it fits. This keeps
	// qualifiers such as "Never" immediately before the matching words.
	first := max(0, hi-width)
	before := text[first:lo]
	last := lastSentenceBreak(before)
	if last >= 0 {
		return strings.TrimLeftFunc(text[first+last+1:], unicode.IsSpace)
	}
	if first == 0 {
		return text
	}

	// A single long line may have no sentence boundaries. Leave some
	// room before the hit and prefer a whole word.
	start := lo - (width-(hi-lo))/3
	for start < lo && !utf8.RuneStart(text[start]) {
		start++
	}
	if next := strings.IndexFunc(text[start:lo], unicode.IsSpace); next >= 0 {
		start += next
	}
	return strings.TrimLeftFunc(text[start:], unicode.IsSpace)
}

// Find the first span covering the most distinct query words. Storing
// only each term's last position bounds space independently of body size.
// Fold for comparison only, retaining the offsets in the original UTF-8.
func bestTerms(text, hint string, width int) (lo, hi int) {
	const maxTerms = 24
	query := make(map[string]int)
	for _, raw := range terms.CodeWords(terms.Focus(hint)) {
		word := terms.Fold(terms.SingularAcronym(raw))
		if len(word) < 2 || terms.IsPromptWord(word) {
			continue
		}
		if _, ok := query[word]; !ok {
			query[word] = len(query)
		}
		if len(query) == maxTerms {
			break
		}
	}
	if len(query) == 0 {
		return 0, 0
	}
	var last [maxTerms]int
	best := 0
	for i, raw := range terms.IndexWords(text) {
		slot, ok := query[terms.Fold(terms.SingularAcronym(raw))]
		if !ok || len(raw) > width {
			continue
		}
		last[slot] = i + 1
		start, end, count := i, i+len(raw), 0
		for _, pos := range last[:len(query)] {
			if pos > 0 && end-(pos-1) <= width {
				start = min(start, pos-1)
				count++
			}
		}
		if count > best {
			lo, hi, best = start, end, count
			if best == len(query) {
				break
			}
		}
	}
	return lo, hi
}
