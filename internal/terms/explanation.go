package terms

import (
	"regexp"
	"strings"
)

// RequestLead matches an optional polite prefix on a focused question.
const RequestLead = `^(?:please )?(?:(?:can|could|would) you (?:please )?)?`

// A question about a process may contain qualifiers or several related
// actions. Keep them all. Instructions for one operation ("how do I ...")
// and explicit navigation requests retain the ordinary ranking.
var (
	behaviorLead            = regexp.MustCompile(`(?i)` + RequestLead + `(?:(?:explain |show me |tell me )?how (?:does|do|is|are) |walk me through |explain |(?:an? )?overview of )([\pL\pN_]+)`)
	subordinateBehaviorLead = regexp.MustCompile(`(?i)([,:;—–]\s+)(?:(?:explain |show me |tell me )?how (?:does|do|is|are) )([\pL\pN_]+)`)
	workVerb                = regexp.MustCompile(`\bworks?(?:[?!.]*$| (?:for|in|when|with|on|across|between)\b)`)
	passiveGet              = regexp.MustCompile(`\bget ([a-z]{3,}ed)\b`)
)

// Explanation extracts the topic of an already focused process question.
// Keep qualifiers intact for both graph ranking and passage selection.
func Explanation(question string) (string, bool) {
	text := strings.Join(strings.Fields(question), " ")
	if m := behaviorLead.FindStringSubmatchIndex(text); m != nil {
		switch strings.ToLower(text[m[2]:m[3]]) {
		case "i", "we", "you", "why", "where", "which":
			return question, false
		}
		// Strip scaffolding before tokenization. Preserve identifiers such
		// as GetSeed and WorkQueue, and qualifiers after the verb.
		text = passiveGet.ReplaceAllString(text[m[2]:], "$1")
		return workVerb.ReplaceAllString(text, " "), true
	}
	if m := subordinateBehaviorLead.FindStringSubmatchIndex(text); m != nil && !strings.Contains(text[:m[0]], "?") {
		switch strings.ToLower(text[m[4]:m[5]]) {
		case "i", "we", "you", "why", "where", "which":
			return question, false
		}
		tail := passiveGet.ReplaceAllString(text[m[4]:], "$1")
		tail = workVerb.ReplaceAllString(tail, " ")
		return text[:m[3]] + tail, true
	}
	return question, false
}
