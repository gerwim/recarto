package terms

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Descriptions of the task and instructions about the response. These
// still participate in ranking when they occur in a substantive sentence.
var framingWords = vocabulary(`
  across actual answer answers anything area begin behavior behaviour bit brief briefly bug bugs
  careful carefully cause change changes changing check clarify codebase concise concisely confused context conventions contribute
  correct coverage current debug debugging design detail details discussion documentation don
  edit editing edits exact existing explain explanation explore first fix fixing follow following
  implementation include including information inspect investigate investigation issue know latest learn
  line lines ll location locations look looking making minimal name names new no now numbers only out patch
  path paths point pointer pointers prefer problem project propose provide question questions quick read
  release relevant reply repo report repository review right safely say see seeing short solution
  something source specific specifically start step steps sure take task thanks think today trace trying
  understand use ve want work working works yet
`)

type sentenceRole uint8

const (
	framing sentenceRole = iota
	supporting
	topic
	question
)

// Focus keeps topic sentences and the original wording of the question.
// Callers still parse explicit scope and output constraints from the raw
// request. A single ordinary sentence and requests without a clear topic
// survive unchanged.
func Focus(text string) string {
	if !strings.ContainsAny(strings.TrimRight(text, ".?!"), ".?!\n,:") {
		return text
	}
	edited := false
	var parts []string
	var roles []sentenceRole
	minimum := supporting
	start := 0
	emit := func(end int) {
		s := strings.TrimSpace(text[start:end])
		start = end
		if s == "" {
			return
		}
		if q := trimQuestionLead(s); q != s {
			s, edited = q, true
		}
		role := classifySentence(s)
		// Code names, acronyms and numbers classify as topics before
		// we examine their first word. They can still be questions.
		if role == question || role == topic && strings.HasSuffix(s, "?") {
			minimum = topic
		}
		parts = append(parts, s)
		roles = append(roles, role)
	}
	for i, r := range text {
		switch r {
		case '\n':
			emit(i + 1)
		case '.', '?', '!':
			// Preserve dotted identifiers, paths and decimal numbers.
			next, _ := utf8.DecodeRuneInString(text[i+1:])
			if unicode.IsSpace(next) {
				emit(i + 1)
			}
		}
	}
	emit(len(text))
	keep := parts[:0]
	for i, role := range roles {
		if role >= minimum {
			keep = append(keep, parts[i])
		}
	}
	if len(keep) == 0 || !edited && len(keep) == len(parts) {
		return text
	}
	return strings.Join(keep, " ")
}

// A question can start after a comma or colon. Only trim a lead-in
// consisting entirely of framing words. Named subjects, conditions and
// paths in the prefix remain part of the evidence request.
func trimQuestionLead(s string) string {
	for i, r := range s {
		if r != ',' && r != ':' {
			continue
		}
		tail := strings.TrimSpace(s[i+1:])
		end := strings.IndexFunc(tail, unicode.IsSpace)
		if end < 0 || !questionWord(strings.ToLower(tail[:end])) {
			continue
		}
		if classifySentence(s[:i]) == framing {
			return tail
		}
		// A longer prefix would contain the same substantive words.
		break
	}
	return s
}

func questionWord(first string) bool {
	switch first {
	case "how", "what", "when", "where", "which", "who", "why":
		return true
	}
	return false
}

func classifySentence(s string) sentenceRole {
	if HasLiteral(s) {
		return topic
	}
	var first string
	var content, guidance int
	for _, token := range Words(s) {
		lower := strings.ToLower(token)
		if first == "" {
			first = lower
		}
		if len(token) < 2 || IsPromptWord(lower) {
			continue
		}
		if framingWords[lower] {
			guidance++
		} else {
			content++
		}
	}
	if content == 0 {
		return framing
	}
	// A yes/no question can supply the subject of a follow-up.
	// Require two content words before a question mark can promote
	// a sentence that otherwise looks like a request for help.
	if questionWord(first) || content >= 2 && strings.HasSuffix(s, "?") {
		if content+guidance >= 2 {
			return question
		}
	} else {
		// Be conservative about short instructions containing a new
		// subject. Keep a clause led by a specific name or action, or a
		// factual scenario with at least two domain words.
		if content <= guidance*2 && (framingWords[first] || first == "please" || first == "also" ||
			(IsPromptWord(first) || first == "i") && (content < 2 || content*2 <= guidance)) {
			return supporting
		}
	}
	return topic
}

// HasLiteral reports an apparent code fragment, quote or number. It may
// be the only useful clue in a sentence or a critical detail in a memory.
func HasLiteral(s string) bool {
	if strings.ContainsAny(strings.TrimRight(s, ".?!"), "\x60/\\_@().\"=") {
		return true
	}
	var prev rune
	for _, r := range s {
		if unicode.IsNumber(r) || unicode.IsUpper(r) && unicode.IsLetter(prev) {
			return true
		}
		prev = r
	}
	return false
}
