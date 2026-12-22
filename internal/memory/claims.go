package memory

import (
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/terms"
)

// Two instructions can have nearly identical word pairs and opposite intent.
// These fields supplement the body fingerprint only after a close match. Keep
// the same merge rules on record, snapshot import, HTTP sync and compaction.
type claim struct {
	title, body, branch, cause string
}

const claimColumns = `m.title, m.body, COALESCE(m.branch,''),
	CASE WHEN m.kind='bug' THEN m.extra ELSE '' END`

func (nm NewMemory) claim() claim {
	cause, _ := nm.Extra["root_cause"].(string)
	return claim{title: nm.Title, body: nm.Body, branch: nm.Branch, cause: cause}
}

func (a claim) compatible(kind Kind, b claim) bool {
	switch kind {
	case KindFeedback:
		// Different occurrences of a reported issue may include different
		// version numbers and paths. Keep the issue grouping policy intact.
		return true
	case KindBug:
		if strings.TrimSpace(a.cause) != strings.TrimSpace(b.cause) {
			return false
		}
	case KindTodo:
		// Completing the task on one branch must not close another branch's work.
		if a.branch != b.branch || !strings.EqualFold(strings.TrimSpace(a.title), strings.TrimSpace(b.title)) {
			return false
		}
	}
	if strings.TrimSpace(a.body) == "" || strings.TrimSpace(b.body) == "" {
		return a.title == b.title && strings.TrimSpace(a.body) == strings.TrimSpace(b.body)
	}
	return a.body == b.body || slices.Equal(claimDetails(a.body), claimDetails(b.body))
}

// MinHash intentionally drops punctuation and repeated words. Compare the
// original spelling and order of literals, operators and polarity markers
// before allowing a merge to discard one version of a claim.
func claimDetails(text string) []string {
	var details []string
	code := false
	for part := range strings.SplitSeq(text, "`") {
		if code {
			details = append(details, part)
		} else {
			for raw := range strings.FieldsSeq(part) {
				if word := claimDetail(raw); word != "" {
					details = append(details, word)
				}
			}
		}
		code = !code
	}
	return details
}

func claimDetail(raw string) string {
	word := strings.Trim(raw, ".,;:?()[]{}\"'“”")
	word = strings.TrimRight(word, "!")
	if terms.HasLiteral(word) || strings.ContainsAny(word, "<>|&!") || strings.HasPrefix(word, "--") || strings.Contains(word, "::") {
		return word
	}
	lower := strings.ToLower(word)
	switch lower {
	case "no", "not", "never", "without", "cannot", "avoid", "forbid",
		"allow", "deny", "enable", "disable", "enabled", "disabled", "off", "true", "false":
		return lower
	}
	if strings.HasSuffix(lower, "n't") || strings.HasSuffix(lower, "n’t") {
		return lower
	}
	return ""
}
