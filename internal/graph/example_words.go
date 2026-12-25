package graph

import (
	"regexp"
	"slices"
	"strings"
)

// Sample inputs often supply more terms than the operation itself.
// Recognize structured numbers (dates, addresses and versions), byte
// values with a leading zero and quoted key/value strings. A single
// number, a code span or a numbered identifier can be the subject.
var sampleValue = regexp.MustCompile(
	`\b[0-9][0-9A-Za-z]*(?:[.\-:+][0-9A-Za-z]+){2,}\b` +
		`|\b0(?:[xX][0-9A-Fa-f]+|[0-9]*[A-Fa-f][0-9A-Fa-f]+[0-9])\b` +
		`|"[^"\s]*[:=][^"\s]*"`)

// Retry an unanswered usage question once. The original prompt still
// drives contextual ranking and scope checks. No change to the caller's
// question, exact-name lookup, snippets or memory retrieval.
func (q conceptQuery) withoutSamples() (conceptQuery, bool) {
	if !q.openQuestion() || q.explain || len(q.hints.Names) > 0 && !q.hints.topicName || strings.Contains(q.text, "`") || !strings.HasSuffix(q.text, "?") {
		return conceptQuery{}, false
	}
	text := sampleValue.ReplaceAllString(q.text, " ")
	if text == q.text {
		return conceptQuery{}, false
	}
	topic := parseConcept(text)
	if !topic.openQuestion() || topic.explain || len(topic.words) < 3 || slices.Equal(q.words, topic.words) {
		return conceptQuery{}, false
	}
	q.words = topic.words
	return q, true
}
