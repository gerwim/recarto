package terms

import "strings"

var queryStopwords = map[string]bool{
	"a": true, "an": true, "the": true, "of": true, "to": true, "in": true,
	"into": true, "for": true, "and": true, "or": true, "on": true, "at": true,
	"by": true, "with": true, "is": true, "are": true, "be": true, "as": true,
	"how": true, "whether": true, "may": true, "can": true, "do": true, "does": true,
	"that": true, "this": true, "from": true, "between": true, "two": true,
	"it": true, "its": true, "their": true, "which": true, "what": true,
	"when": true, "where": true, "who": true, "a's": true, "per": true,
}

var promptWords = vocabulary(`about actually after again against all already also am another any because been before being both but
		class code component could currently did doing done during each enough even every file files find function
		give had has have haven having help here if just let lets like many me method might more much my need one other our over particular
		please re routine same should show some still tell than there these they thing those
		through too tool up us using via was we were while why will would you your`)

func vocabulary(words string) map[string]bool {
	m := map[string]bool{}
	for word := range strings.FieldsSeq(words) {
		m[word] = true
	}
	return m
}

// IsStopword reports common function words in lowercase query text.
func IsStopword(word string) bool { return queryStopwords[word] }

// IsPromptWord also covers common phrasing in requests to coding
// agents. A literal symbol lookup can still use these words as names.
func IsPromptWord(word string) bool { return queryStopwords[word] || promptWords[word] }
