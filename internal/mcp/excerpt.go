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
	if len(prefix) == 0 {
		return ""
	}
	if snippet := recallPassage(text, hint, len(prefix)); len(snippet) < len(text) && !strings.HasPrefix(text, snippet) {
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

// Find the first span covering the strongest set of distinct query terms,
// matching regular English singular/plural variants with slight preference
// for the caller's exact spelling.
func bestTerms(text, hint string, width int) (lo, hi int) {
	const maxTerms = 24
	focused := terms.Focus(hint)
	var qWords []string
	qExact := make(map[string]int)
	qStem := make(map[string]int)
	qAbbrev := make(map[string]int)
	qCompound := make(map[string]int)
	for _, raw := range terms.CodeWords(focused) {
		word := terms.Fold(terms.SingularAcronym(raw))
		if len(word) < 2 || terms.IsPromptWord(word) {
			continue
		}
		stem := excerptStem(word)
		abbr := excerptAbbrev(stem)
		comp := excerptCompoundRoot(word)
		if _, ok := qExact[word]; ok {
			continue
		}
		if _, ok := qStem[stem]; ok {
			continue
		}
		if abbr != "" {
			if _, ok := qAbbrev[abbr]; ok {
				continue
			}
		}
		slot := len(qWords)
		qExact[word] = slot
		qStem[stem] = slot
		if abbr != "" {
			qAbbrev[abbr] = slot
		}
		if comp != "" {
			if _, exists := qCompound[comp]; !exists {
				qCompound[comp] = slot
			}
		}
		qWords = append(qWords, word)
		if len(qWords) == maxTerms {
			break
		}
	}
	if len(qWords) == 0 {
		return 0, 0
	}
	_, queryMentionsTest := qStem["test"]
	type spanHit struct {
		start, end int
		slot       int
		weight     float64
	}
	var hits []spanHit
	for i, raw := range terms.IndexWords(text) {
		if len(raw) > width {
			continue
		}
		folded := terms.Fold(terms.SingularAcronym(raw))
		if len(folded) < 2 {
			continue
		}
		slot, ok := qExact[folded]
		weight := 1.0
		if !ok {
			stem := excerptStem(folded)
			slot, ok = qStem[stem]
			weight = 0.95
			if !ok {
				if abbr := excerptAbbrev(stem); abbr != "" {
					slot, ok = qAbbrev[abbr]
					weight = 0.90
				}
			}
			if !ok {
				if slot, ok = qCompound[stem]; ok {
					weight = 0.88
				} else if comp := excerptCompoundRoot(folded); comp != "" {
					if slot, ok = qStem[comp]; ok {
						weight = 0.88
					}
				}
			}
		}
		if !ok {
			continue
		}
		if !queryMentionsTest && inTestIdentifier(text, i) {
			weight *= 0.70
		}
		if len(hits) > 0 && hits[len(hits)-1].start == i && hits[len(hits)-1].slot == slot {
			if i+len(raw) > hits[len(hits)-1].end {
				hits[len(hits)-1].end = i + len(raw)
			}
			if weight > hits[len(hits)-1].weight {
				hits[len(hits)-1].weight = weight
			}
			continue
		}
		hits = append(hits, spanHit{start: i, end: i + len(raw), slot: slot, weight: weight})
	}
	var best float64
	for k, h := range hits {
		var slotBest [maxTerms]float64
		start, end := h.start, h.end
		for j := k; j >= 0; j-- {
			prev := hits[j]
			if end-prev.start > width {
				break
			}
			if prev.weight > slotBest[prev.slot] {
				start = min(start, prev.start)
				slotBest[prev.slot] = prev.weight
			}
		}
		var score float64
		for s := range qWords {
			score += slotBest[s]
		}
		if score > best+1e-9 {
			lo, hi, best = start, end, score
		}
	}
	return lo, hi
}

func inTestIdentifier(text string, pos int) bool {
	start := pos
	for start > 0 {
		c := text[start-1]
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' {
			start--
			continue
		}
		break
	}
	rest := text[start:]
	return len(rest) > 4 && strings.HasPrefix(rest, "Test") && rest[4] >= 'A' && rest[4] <= 'Z' ||
		strings.HasPrefix(rest, "test_")
}

func excerptStem(w string) string {
	if len(w) >= 5 && strings.HasSuffix(w, "ies") {
		return w[:len(w)-3] + "y"
	}
	if len(w) >= 5 && (strings.HasSuffix(w, "ches") || strings.HasSuffix(w, "shes") || strings.HasSuffix(w, "xes") || strings.HasSuffix(w, "sses")) {
		return w[:len(w)-2]
	}
	if len(w) >= 4 && !strings.HasSuffix(w, "ss") && !strings.HasSuffix(w, "us") && !strings.HasSuffix(w, "is") {
		return strings.TrimSuffix(w, "s")
	}
	return w
}

func excerptCompoundRoot(w string) string {
	if len(w) < 7 {
		return ""
	}
	for _, p := range []string{"multi", "auto", "mono", "non", "pre", "sub"} {
		if rest, ok := strings.CutPrefix(w, p); ok && len(rest) >= 5 {
			return excerptStem(rest)
		}
	}
	return ""
}

// Map common software prose nouns and their standard code abbreviations
// to a shared token at lower weight than exact or plural matches.
func excerptAbbrev(stem string) string {
	switch stem {
	case "cfg", "config", "configuration":
		return "config"
	case "doc", "documentation":
		return "doc"
	case "repo", "repository":
		return "repo"
	case "tx", "txn", "transaction":
		return "tx"
	case "ctx", "context":
		return "ctx"
	case "dir", "directory":
		return "dir"
	case "arg", "argument":
		return "arg"
	case "param", "parameter":
		return "param"
	case "ref", "reference":
		return "ref"
	case "def", "definition":
		return "def"
	case "env", "environment":
		return "env"
	case "db", "database":
		return "db"
	case "msg", "message":
		return "msg"
	case "err", "error":
		return "err"
	case "auth", "authentication":
		return "auth"
	case "impl", "implementation":
		return "impl"
	case "spec", "specification":
		return "spec"
	case "pkg", "package":
		return "pkg"
	case "cmd", "command":
		return "cmd"
	}
	return ""
}
