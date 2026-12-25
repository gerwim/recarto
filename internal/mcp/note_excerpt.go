package mcp

import (
	"regexp"
	"strings"
)

// Notes without structured bug fields often repeat the symptom in the
// title and opening lines. If the matching clause has a labelled answer,
// show the author's wording. Keep the matching text for literal lookups.
func (r taskRequest) noteExcerpt(text string) string {
	if len(text) <= previewBytes || r.literal != "" {
		return taskExcerpt(text, r.in.Task)
	}
	const width = previewBytes - len(excerptMarker)
	lo, hi := bestTerms(text, r.in.Task, width*2/3)
	if hi == 0 {
		return taskPreview(text)
	}
	if answer := r.answerAfter(text, lo, hi); answer != "" {
		return taskPreviewAt(text, answer)
	}
	match := matchingPassage(text, width, lo, hi)
	if strings.HasPrefix(match, "- ") || strings.HasPrefix(match, "* ") {
		match = withListHeading(text, match, width, hi)
	}
	return taskPreviewAt(text, match)
}

// A list's introductory sentence can reverse the meaning of its items.
// Include it with the first item only when both fit in the same window.
func withListHeading(text, match string, width, hi int) string {
	before := strings.TrimRight(text[:len(text)-len(match)], " \t")
	line, ok := strings.CutSuffix(before, "\n")
	line = strings.TrimRight(line, " \t\r")
	if !ok || !strings.HasSuffix(line, ":") {
		return match
	}
	first := max(0, hi-width)
	if len(line) <= first {
		return match
	}
	last := lastSentenceBreak(line[first:])
	if last < 0 && first != 0 {
		return match
	}
	return strings.TrimLeft(text[first+last+1:], " \t\r\n")
}

// A label starts a sentence or a Markdown heading. The second capture
// distinguishes causes from remedies. The third is a weaker indication
// of a change, used only in the absence of an explicit label.
var (
	answerStart = regexp.MustCompile(`(?im)(?:[\r\n]|[.!?;—–][ \t]+)[ \t]*` +
		`((?:#{1,6}[ \t]+|\*\*)?(?:` +
		`(?:(root cause|cause|diagnosis|rationale)|fix(?:es)?|solutions?|workarounds?|resolution|decision|changes?|` +
		`(?:[A-Za-z-]+ )?(?:answer|verdict|conclusion)|(?:key )?lessons?|mitigation)` +
		`(?:\*\*)?(?:[ \t]*\([^)\r\n]*\))?(?::|[ \t]*\r?$| (?:was|is|found)\b)|fixed (?:in|with|by|at)\b|(added|now) ))`)
	sectionBreak = regexp.MustCompile(`(?i)(?:\n[ \t]*(?:\r?\n|#|\x60{3}|~~~|[-*] |[0-9]+[.)] )|` +
		`(?:\n|[.!?] )[ \t]*(?:issue|problem|symptom|question):)`)
)

func (r taskRequest) answerAfter(text string, lo, hi int) string {
	// Look ahead at most two preview lengths. A heading can begin
	// the next paragraph, but never borrow an answer from a later issue.
	end := min(len(text), hi+2*previewBytes)
	causeStart, change := -1, -1
	for _, hit := range answerStart.FindAllStringSubmatchIndex(text[lo:end], -1) {
		start := lo + hit[2]
		gap := strings.TrimRight(text[lo:start], " \t\r\n")
		if sectionBreak.MatchString(gap) {
			break
		}
		cause := hit[4] >= 0
		if r.cause && !r.fix && !cause || r.fix && !r.cause && cause {
			continue
		}
		if strings.TrimSpace(text[lo+hit[1]:end]) == "" {
			continue
		}
		if hit[6] >= 0 {
			if change < 0 {
				change = start
			}
			continue
		}
		if cause && !r.cause {
			if causeStart < 0 {
				causeStart = start
			}
			continue
		}
		// Prefer a paired diagnosis and remedy when both are close.
		// Otherwise a long diagnosis can hide the entire remedy.
		if causeStart >= 0 && start-causeStart < (previewBytes-len(excerptMarker))/2 {
			return text[causeStart:]
		}
		return text[start:]
	}
	if causeStart >= 0 {
		return text[causeStart:]
	}
	if change >= 0 {
		return text[change:]
	}
	return ""
}
