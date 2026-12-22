package graph

import (
	"regexp"
	"strings"
)

// Hierarchy questions ask for the other end of a direct type edge.
// Ordinary "where is X implemented?" requests still seek X itself.
func (h TaskHints) TypeQuestion() bool {
	return h.Direction == "down" || h.Direction == "up"
}

const (
	resultTypes  = `(?P<kind>class(?:es)?|interfaces?|types?|traits?|structs?|records?)`
	typeTarget   = `(?:(?:the\s+)?(?:class|interface|type|trait|struct|record)\s+)?` + taskSubject
	relationship = `(?P<verb>implements?|extends?|(?:inherits?|derives?)\s+from|subclass(?:es)?)`
)

var (
	createTypes      = regexp.MustCompile(`(?i)\b(?:add|implement|create|generate|design|write|define)(?:\s+(?:the|some|new|a|an))*\s+$`)
	hierarchyCue     = regexp.MustCompile(`(?i)\b(?:implement(?:s|ing|ations|ers|ed)?|extend(?:s|ing)?|inherit(?:s|ing)?|derive(?:s|d|ing)?|base|parent|superclass(?:es)?|supertypes?|subclass(?:es)?|subtypes?)\b`)
	hierarchyPhrases = []struct {
		direction string
		re        *regexp.Regexp
	}{
		{"down", regexp.MustCompile(`(?i)\b(?:who|what|which|` + resultTypes + `)\s+` + relationship + `\s+` + typeTarget)},
		{"down", regexp.MustCompile(`(?i)\b` + resultTypes + `\s+(?P<verb>implementing|extending|(?:inheriting|deriving)\s+from)\s+` + typeTarget)},
		{"down", regexp.MustCompile(`(?i)\b(?P<verb>implementations|implementers|subclasses|subtypes|derived\s+(?:classes|types))\s+(?:of|for)\s+` + typeTarget)},
		{"up", regexp.MustCompile(`(?i)\b(?:what|which)(?:\s+` + resultTypes + `)?\s+does\s+` + typeTarget + `\s+` + relationship + `\b`)},
		{"up", regexp.MustCompile(`(?i)\b(?:base\s+types?|base\s+class(?:es)?|parent\s+class(?:es)?|superclass(?:es)?|supertypes?)\s+(?:of|for)\s+` + typeTarget)},
		{"up", regexp.MustCompile(`(?i)\b` + resultTypes + `\s+(?:are\s+)?(?P<verb>implemented|extended)\s+by\s+` + typeTarget)},
	}
)

func (h *TaskHints) hierarchyQuestion(text string) bool {
	if !hierarchyCue.MatchString(text) {
		return false
	}
	for _, pattern := range hierarchyPhrases {
		loc := pattern.re.FindStringSubmatchIndex(text)
		if loc == nil {
			continue
		}
		if createTypes.MatchString(text[:loc[0]]) {
			return false
		}
		capture := func(key string) string {
			i := 2 * pattern.re.SubexpIndex(key)
			if i < 0 || loc[i] < 0 {
				return ""
			}
			return text[loc[i]:loc[i+1]]
		}
		tail := text[loc[1]:]
		if !subjectBoundary.MatchString(tail) || !h.subject(capture("subject"), tail, "") {
			return false
		}
		h.Direction = pattern.direction
		switch kind := strings.ToLower(capture("kind")); kind {
		case "class", "classes":
			h.Kind = "class"
		case "type", "types", "":
		default:
			h.Kind = strings.TrimSuffix(kind, "s")
		}
		switch verb := strings.ToLower(capture("verb")); {
		case strings.HasPrefix(verb, "implement"):
			h.Relation = "implements"
		case verb != "" && verb != "subtypes":
			h.Relation = "extends"
		}
		return true
	}
	return false
}
