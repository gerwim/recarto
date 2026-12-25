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
	snippet, ok := r.notePassage(text, previewBytes)
	if !ok {
		return taskPreview(text)
	}
	return taskPreviewAt(text, snippet)
}

func recallPassage(text, hint string, width int) string {
	if len(text) <= width || hint == "" || width < 32 {
		return text
	}
	_, cause, fix := hintFocus(hint)
	req := taskRequest{in: TaskContextInput{Task: hint}, cause: cause, fix: fix}
	snippet, ok := req.notePassage(text, width)
	if !ok {
		return text
	}
	return snippet
}

func (r taskRequest) notePassage(text string, outerWidth int) (string, bool) {
	width := outerWidth - len(excerptMarker)
	if width <= 0 {
		return text, false
	}
	lo, hi := bestTerms(text, r.in.Task, width*2/3)
	if hi == 0 {
		return text, false
	}
	if answer := r.answerAfter(text, lo, hi); answer != "" {
		if strings.HasPrefix(strings.ToLower(answer), "rationale:") {
			if lead := r.paragraphDecisionBeforeRationale(text, len(text)-len(answer), max(hi, len(text)-len(answer)+12)); lead != "" {
				return lead, true
			}
		}
		return r.focusLongAnswer(answer, width), true
	}
	if lead := r.paragraphDecisionBeforeRationale(text, lo, hi); lead != "" {
		return lead, true
	}
	match := matchingPassage(text, width, lo, hi)
	if strings.HasPrefix(match, "- ") || strings.HasPrefix(match, "* ") {
		match = withListHeading(text, match, width, hi)
	} else if foundLead.MatchString(match) {
		match = trimFoundLabelPreamble(match, true)
	}
	return match, true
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
	causeStart, causeFound, change := -1, false, -1
	for _, hit := range answerStart.FindAllStringSubmatchIndex(text[lo:end], -1) {
		start := lo + hit[2]
		matchedLabel := strings.ToLower(text[start : lo+hit[1]])
		isFoundLabel := strings.HasSuffix(matchedLabel, " found")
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
				causeStart, causeFound = start, isFoundLabel
			}
			continue
		}
		// Prefer a paired diagnosis and remedy when both are close.
		// Otherwise a long diagnosis can hide the entire remedy.
		if causeStart >= 0 && start-causeStart < (previewBytes-len(excerptMarker))/2 {
			return trimFoundLabelPreamble(text[causeStart:], causeFound)
		}
		return trimFoundLabelPreamble(text[start:], isFoundLabel)
	}
	if causeStart >= 0 {
		return trimFoundLabelPreamble(text[causeStart:], causeFound)
	}
	if change >= 0 {
		return text[change:]
	}
	return ""
}

// When a "... found <how>:" label carries a long parenthetical harness
// clause before its colon (consuming over half the preview budget), advance
// past ": " so the actual diagnosis remains visible.
func trimFoundLabelPreamble(ans string, isFoundLabel bool) string {
	if !isFoundLabel {
		return ans
	}
	const width = previewBytes - len(excerptMarker)
	line := ans
	if nl := strings.IndexByte(line, '\n'); nl >= 0 {
		line = line[:nl]
	}
	if colon := strings.Index(line, ": "); colon >= width/2 && colon <= width && !strings.Contains(line[:colon], ". ") {
		rest := strings.TrimLeft(ans[colon+2:], " \t")
		if rest != "" {
			return rest
		}
	}
	return ans
}

// When a multi-part single-paragraph remedy exceeds previewBytes and its
// opening clauses share no terms with the task, focus on the matching
// sub-clause inside the same section rather than truncating at part 1.
func (r taskRequest) focusLongAnswer(ans string, width int) string {
	if len(ans) <= previewBytes {
		return ans
	}
	section := ans[:min(len(ans), 3*previewBytes)]
	if brk := sectionBreak.FindStringIndex(section); brk != nil {
		section = section[:brk[0]]
	}
	if next := answerStart.FindStringSubmatchIndex(section[1:]); next != nil {
		section = section[:1+next[2]]
	}
	if len(section) <= previewBytes {
		return ans
	}
	if _, earlyHi := bestTerms(section[:width], r.in.Task, width*2/3); earlyHi != 0 {
		return ans
	}
	lo2, hi2 := bestTerms(section, r.in.Task, width*2/3)
	if hi2 <= width {
		return ans
	}
	first := max(0, hi2-width)
	if semi := strings.LastIndex(section[first:lo2], "; "); semi >= 0 {
		return strings.TrimLeft(section[first+semi+2:], " \t")
	}
	return matchingPassage(section, width, lo2, hi2)
}

var (
	foundLead           = regexp.MustCompile(`(?i)^(?:#{1,6}[ \t]+|\*\*)?(?:root cause|cause|diagnosis)(?:\*\*)? found\b`)
	paragraphAnswerLead = regexp.MustCompile(`(?i)^(?:#{1,6}[ \t]+|\*\*)?(?:fix(?:es)?|solutions?|workarounds?|resolution|decision|changes?)(?:\*\*)?:[ \t]+\S`)
	rationaleClause     = regexp.MustCompile(`(?i)(?:[.!?;—–][ \t]+)(?:rationale|why|motivation):[ \t]+`)
)

// Notes that lead a paragraph with "CHANGE: ..." or "Decision: ..." often
// restate the user-facing symptom in a trailing "Rationale: ..." sentence.
// Unless the caller asked why, surface the paragraph's leading rule.
func (r taskRequest) paragraphDecisionBeforeRationale(text string, lo, hi int) string {
	if r.cause {
		return ""
	}
	paraStart := 0
	if idx := strings.LastIndex(text[:lo], "\n\n"); idx >= 0 {
		paraStart = idx + 2
	} else if idx := strings.LastIndex(text[:lo], "\r\n\r\n"); idx >= 0 {
		paraStart = idx + 4
	}
	paraStart += len(text[paraStart:lo]) - len(strings.TrimLeft(text[paraStart:lo], " \t\r\n"))
	if paraStart >= lo || sectionBreak.MatchString(text[paraStart:lo]) {
		return ""
	}
	end := min(len(text), hi)
	if !paragraphAnswerLead.MatchString(text[paraStart:]) || !rationaleClause.MatchString(text[paraStart:end]) {
		return ""
	}
	return text[paraStart:]
}
