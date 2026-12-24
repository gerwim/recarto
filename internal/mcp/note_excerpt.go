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
	return taskPreviewAt(text, matchingPassage(text, width, lo, hi))
}

// A label starts a sentence or a Markdown heading. The second capture
// distinguishes causes from remedies for requests naming just one.
var (
	answerStart = regexp.MustCompile(`(?im)(?:[\r\n]|[.!?;—–][ \t]+)[ \t]*` +
		`((?:#{1,6}[ \t]+|\*\*)?(?:` +
		`(?:(root cause|cause|diagnosis|rationale)|fix|solution|workaround|resolution|decision|(?:key )?lesson|answer|mitigation)` +
		`(?:\*\*)?(?:[ \t]*\([^)\r\n]*\))?(?::|[ \t]*\r?$)|fixed (?:in|with|by|at)\b))`)
	sectionBreak = regexp.MustCompile(`(?i)(?:\n[ \t]*(?:\r?\n|#|\x60{3}|~~~|[-*] |[0-9]+[.)] )|` +
		`(?:\n|[.!?] )[ \t]*(?:issue|problem|symptom|question):)`)
)

func (r taskRequest) answerAfter(text string, lo, hi int) string {
	// Look ahead at most two preview lengths. A heading can begin
	// the next paragraph, but never borrow an answer from a later issue.
	end := min(len(text), hi+2*previewBytes)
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
		if strings.TrimSpace(text[lo+hit[1]:end]) != "" {
			return text[start:]
		}
	}
	return ""
}
