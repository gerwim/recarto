package terms

import (
	"regexp"
	"strings"
)

// Require one closed, single-line phrase. Keep apostrophes inside words
// and allow punctuation in the message, including paths and identifiers.
var quotedPhrase = regexp.MustCompile("(?:^|[\\s(,:])(\"[^\"\\r\\n]+\"|'[^'\\r\\n]+'|\x60[^\x60\\r\\n]+\x60|“[^”\\r\\n]+”)")

// LiteralLookup separates the text to find from the instructions and
// file scope around it. Quoted topics and single names still belong to
// the ordinary symbol and prose planners.
func LiteralLookup(question string) (literal, outside string) {
	loc := quotedPhrase.FindAllStringSubmatchIndex(question, 2)
	if len(loc) != 1 {
		return "", question
	}
	start, end := loc[0][2], loc[0][3]
	phrase := question[start:end]
	if phrase[0] == '"' || phrase[0] == '\'' || phrase[0] == '\x60' {
		phrase = phrase[1 : len(phrase)-1]
	} else {
		phrase = strings.TrimSuffix(strings.TrimPrefix(phrase, "“"), "”")
	}
	if len(strings.Fields(phrase)) < 2 || strings.TrimSpace(phrase) != phrase {
		return "", question
	}
	outside = question[:start] + " " + question[end:]
	location := strings.Trim(outside, " \t\r\n.?!") == ""
	lower := strings.ToLower(outside)
	if strings.Contains(lower, "n't") || strings.Contains(lower, "n’t") {
		return "", question
	}
	for _, w := range Words(lower) {
		switch w {
		case "where", "locate", "find", "search", "grep", "literal":
			location = true
		case "not", "except", "skip", "exclude", "excluding", "ignore", "without", "instead", "never":
			return "", question
		}
	}
	if !location {
		return "", question
	}
	return phrase, outside
}
