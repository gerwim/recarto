package terms

import (
	"strings"
	"testing"
)

func TestQuestionPhrases(t *testing.T) {
	p := QuestionPhrases("How does a job retry if the lease is no longer valid?", []string{"job", "retry", "lease", "valid"})
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"Lease is no longer valid.", true},
		{"f'{lease} is no longer valid'", true},
		{"release is no longer valid", false},
		{"other_lease is no longer valid", false},
		{"lease is no longer validUntil", false},
		{"lease is no longer valid_now", false},
		{"lease is no longer validé", false},
		{"lease is no longer viable", false},
		{"lease is no\nlonger valid", false},
		{"lease is no", false},
	} {
		if got := p.Match(tc.text); got != tc.want {
			t.Errorf("%q matched %v", tc.text, got)
		}
	}
	for _, question := range []string{
		"lease is valid", "lease is not a lease", "lease is no longer available",
		strings.Repeat("padding ", 32) + "lease is no longer valid",
	} {
		if p := QuestionPhrases(question, []string{"lease", "valid"}); len(p) > 0 {
			t.Errorf("unexpected phrases for %q: %v", question, p)
		}
	}
}
