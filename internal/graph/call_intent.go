package graph

import "regexp"

func (h *TaskHints) callQuestion(text string) bool {
	if !callCue.MatchString(text) {
		return false
	}
	for _, pattern := range callPhrases {
		loc := pattern.re.FindStringSubmatchIndex(text)
		if loc == nil {
			continue
		}
		if !h.subject(text[loc[2]:loc[3]], text[loc[1]:], "") {
			return false
		}
		h.Direction = pattern.direction
		h.WantsTests = h.Direction == "callers" && intentOf(text) == testSearch
		return true
	}
	return false
}

const callNoun = `(?:functions?|methods?|routines?|tests?|code|classes|modules?)`

var (
	callCue     = regexp.MustCompile(`(?i)\b(?:call(?:s|ed|ers?|ees?)?|invoke[ds]?)\b`)
	callPhrases = []struct {
		direction string
		re        *regexp.Regexp
	}{
		{"callees", regexp.MustCompile(`(?i)\b(?:what|which)(?:\s+` + callNoun + `)?\s+does\s+` + taskSubject + `\s+(?:call|invoke)\b`)},
		{"callees", regexp.MustCompile(`(?i)\b(?:(?:called|invoked)\s+by|calls\s+from|callees?\s+(?:of|for))\s+` + taskSubject)},
		{"callers", regexp.MustCompile(`(?i)\b(?:where|how)\s+(?:is|was|gets)\s+` + taskSubject + `\s+(?:called|invoked)\b`)},
		{"callers", regexp.MustCompile(`(?i)\b(?:callers?\s+(?:of|for)|calls\s+to|(?:who|what|where\s+do\s+we|` + callNoun + `)\s+(?:calls?|invokes?))\s+` + taskSubject)},
	}
)
