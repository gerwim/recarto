package graph

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/terms"
)

// Match the entire request. "How do refunds work after a timeout?" needs
// the specific timeout evidence, even when ordinary refunds are more popular.
const (
	overviewLead  = terms.RequestLead
	overviewTopic = `(?:(?:the|an?|our) )?(.+)`
	overviewScope = `(?: (?:here|in (?:this|the) (?:repo|project|codebase|repository|app|application)))?$`
)

var overviewPatterns = []*regexp.Regexp{
	regexp.MustCompile(overviewLead + `(?:explain |show me |tell me )?how (?:(?:do|does) )?` + overviewTopic + ` works?` + overviewScope),
	regexp.MustCompile(overviewLead + `(?:(?:(?:give|show) me )?(?:(?:an?|the) )?(?:high[- ]level )?overview of|walk me through|explain|tell me about) ` + overviewTopic + `$`),
}

func (q conceptQuery) behaviorTopic() (string, bool) {
	if q.intent != implementationSearch || q.hints.Direction != "" || q.hints.Definition ||
		q.hints.TypeQuestion() || q.hints.WantsTests || len(q.hints.Files) > 0 {
		return q.text, false
	}
	return terms.Explanation(q.text)
}

// Use the focused question, so instructions about the response do not
// change either retrieval or the evidence provided by task context.
func (q conceptQuery) overviewTerms(worktree string) []string {
	if len(q.hints.Names)+len(q.hints.Files) > 0 || q.intent != implementationSearch {
		return nil
	}
	text := strings.ToLower(strings.Join(strings.Fields(q.text), " "))
	text = strings.TrimRight(text, "?!.")
	text = strings.TrimSuffix(text, " end to end")
	text = strings.TrimSuffix(text, " end-to-end")
	text = strings.TrimSuffix(text, ",")
	// Only strip a repository suffix for the current worktree. Preserve
	// other qualifiers such as "in production" for the ordinary search.
	text = strings.TrimSuffix(text, " in "+strings.ToLower(filepath.Base(worktree)))
	for _, pattern := range overviewPatterns {
		m := pattern.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		topic := m[1]
		if strings.HasPrefix(topic, "i ") || strings.ContainsAny(topic, "?!.,:;/") || testsCue.MatchString(topic) {
			return nil
		}
		words := searchWords(topic, 5)
		if len(words) == 0 || len(words) > 4 || slices.ContainsFunc(words, func(w string) bool {
			// A noun can be part of a feature name, as in "code review".
			return w != "code" && w != "tool" && graphFiller(w)
		}) {
			return nil
		}
		return words
	}
	return nil
}

// Both entry points describe a feature. Use one canonical question for
// the structural search and the documentation fallback, including their
// relevance checks and contextual model input.
func (q conceptQuery) overviewPlan(worktree string, explicit bool) (conceptQuery, bool) {
	words := q.overviewTerms(worktree)
	if explicit && len(words) == 0 {
		topic := q.text
		if len(q.hints.Names) == 0 {
			// Treat acronym plurals as prose. Keep mixed-case identifiers
			// intact until searchWords can split their components.
			topic = strings.ToLower(topic)
		}
		words = searchWords(topic, maxConceptTerms)
	}
	if len(words) == 0 {
		return conceptQuery{}, false
	}
	return conceptQuery{text: strings.Join(words, " "), words: words, question: true, explain: true, intent: implementationSearch}, true
}
