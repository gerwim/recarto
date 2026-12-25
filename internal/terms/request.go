package terms

import (
	"regexp"
	"strings"
)

// Request separates search text from explicit scope before ranking or
// question focusing. A directive must be a complete, unquoted clause.
// For example, "why does the build skip tests?" is an ordinary question.
type Request struct {
	Text         string
	ExcludeTests bool
}

var testExclusion = regexp.MustCompile(`(?i)(?:^|[.,?!;\n])\s*((?:please\s+)?(?:` +
	`(?:exclude|omit|skip|ignore|do\s+not\s+include|don't\s+include)\s+(?:all\s+)?(?:test\s+files|tests)|no\s+tests` +
	`))\s*(?:$|[.,!;\n])`)

func ParseRequest(text string) Request {
	matches := testExclusion.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return Request{Text: text}
	}
	quotes := quotedPhrase.FindAllStringIndex(text, -1)
	for _, loc := range matches {
		for len(quotes) > 0 && quotes[0][1] <= loc[2] {
			quotes = quotes[1:]
		}
		if len(quotes) > 0 && quotes[0][0] <= loc[2] {
			continue
		}
		left := strings.TrimRight(strings.TrimSpace(text[:loc[2]]), ",;")
		right := strings.TrimSpace(text[loc[1]:])
		return Request{Text: strings.TrimSpace(left + " " + right), ExcludeTests: true}
	}
	return Request{Text: text}
}
