package graph

import (
	"regexp"
	"slices"
	"strings"
)

// Each form captures an optional declaration kind followed by exactly one
// identifier. Keep the kind for choosing between declarations of the same
// name, even when the name was already a strong code clue.
const (
	declarationKind = `(function|method|routine|class|type|interface|struct|record|enum|trait|constant|variable|field|property|macro|symbol)`
	typedSubject    = declarationKind + `\s+(?:(?:named|called)\s+)?`
	defSubject      = `(?:(?:the|our)\s+)?(?:` + typedSubject + `)?` + taskSubject
)

var (
	testsCue          = regexp.MustCompile(`(?i)\b(?:tests?|coverage)\b`)
	definitionCue     = regexp.MustCompile(`(?i)\b(?:where|which|what|definition|declaration|implementation|signature|source|find|open|locate|show|explain)\b`)
	definitionPhrases = []*regexp.Regexp{
		regexp.MustCompile(`(?i)\bwhere\s+(?:is\s+)?` + defSubject + `\s+(?:is\s+)?(?:declared|defined|implemented|located|lives)\b`),
		regexp.MustCompile(`(?i)\b(?:definition|declaration|implementation|signature|source(?:\s+code)?)\s+(?:of|for)\s+` + defSubject),
		regexp.MustCompile(`(?i)\b(?:which|what)\s+(?:(?:source|code)\s+)?(?:file|module|package)\s+(?:declares|defines|implements|contains)\s+` + defSubject),
		regexp.MustCompile(`(?i)\bwhere\s+(?:do\s+(?:we|you)\s+(?:define|declare|implement)|can\s+(?:I|we)\s+find)\s+` + defSubject),
		regexp.MustCompile(`(?i)\b(?:find|open|locate|explain|show(?:\s+me)?)\s+(?:the\s+)?` + typedSubject + taskSubject),
	}
)

func (h *TaskHints) definitionQuestion(text string) {
	if !definitionCue.MatchString(text) {
		return
	}
	for _, re := range definitionPhrases {
		loc := re.FindStringSubmatchIndex(text)
		if loc == nil {
			continue
		}
		var kind string
		if loc[2] >= 0 {
			kind = strings.ToLower(text[loc[2]:loc[3]])
		}
		tail := text[loc[1]:]
		if subjectBoundary.MatchString(tail) && h.subject(text[loc[4]:loc[5]], tail, kind) {
			h.Definition, h.Kind = true, kind
			h.WantsTests = testsCue.MatchString(text)
		}
		return
	}
}

// An explicit path takes precedence over a kind inferred from prose.
// Prefer the stated kind among equally good names, but retain the existing
// candidates if the language calls that construct something else.
func (h TaskHints) preferDeclarations(hits []SearchResult) []SearchResult {
	if len(hits) == 0 {
		return hits
	}
	if i := slices.IndexFunc(hits, func(r SearchResult) bool { return r.Score < hits[0].Score }); i >= 0 {
		hits = hits[:i]
	}
	preferred := func(r SearchResult) bool {
		switch h.Kind {
		case "type":
			return IsTypeKind(r.Kind)
		case "routine":
			return r.Kind == "function" || r.Kind == "method"
		default:
			return h.Kind == r.Kind
		}
	}
	if h.Kind != "" && slices.ContainsFunc(hits, preferred) {
		hits = slices.DeleteFunc(hits, func(r SearchResult) bool { return !preferred(r) })
		for i := range hits {
			// A smaller bonus than the 0.5 between a suffix and full
			// spelling gives other repositories the same ordering.
			hits[i].Score += 0.25
		}
	}
	return hits
}
