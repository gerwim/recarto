package memory

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
)

func TestPlainMemoryQuestion(t *testing.T) {
	for _, tc := range []struct {
		s    string
		want bool
	}{
		{"Why does the redirect change the URL?", true},
		{"Which file holds the CSV import?", true},
		{"Does the command line accept a flag?", true},
		{"Can the OldHandler process that request?", false},
		{"Can the editor generate I18N files?", false},
		{"Why does the client ignore HTTP_STATUS?", false},
		{"Why does this read io.go?", false},
		{"Why does it check \"HTTP\"?", false},
		{"Why does it pass SIGTERM?", false},
		{"Why does it check 300?", false},
		{"Why " + strings.Repeat("would ", 300) + "this fail?", false},
	} {
		if got := plainQuestion(tc.s); got != tc.want {
			t.Errorf("plainQuestion(%q) = %t, want %t", tc.s, got, tc.want)
		}
	}
}

func TestTwoTermsNeedIndependentEvidence(t *testing.T) {
	for _, tc := range []struct {
		question, text string
		want           bool
	}{
		{"Which previews are cached?", "Preview images are cached.", true},
		{"How long do we keep transaction logs?", "PruneTransactionLogs deletes old entries.", true},
		{"Which delivery option costs less?", "Delivery price", true},
		{"Does the preview show other previews?", "Preview", false},
		{"How does a report work?", "How does a report", false},
		{"Where does the counter decrease?", "Report queue", false},
		{"What are the dog and puppy called?", "Dog", false},
	} {
		if got := twoTerms(tc.question, tc.text); got != tc.want {
			t.Errorf("twoTerms(%q,%q) = %t, want %t", tc.question, tc.text, got, tc.want)
		}
	}
}

func TestCorroboratedNoteNeedsIndependentSupport(t *testing.T) {
	q := RecallQuery{TaskHint: "What lets us preview cached images in the CLI?"}
	note := "preview cached images"
	rest := unmatchedQuestion(q.TaskHint, note)
	good := embedding.Default().Embed(rest)
	for _, tc := range []struct {
		name                 string
		files, symbols       []string
		competitor, coverage float64
		vector               []float32
		want                 string
	}{
		{"clear overlap", nil, nil, .31, .26, good, "a"},
		{"ambiguous", nil, nil, .34, .26, good, ""},
		{"no evidence for remainder", nil, nil, .20, .26, nil, ""},
		{"anchored file", []string{"app.go"}, nil, .2, .26, good, ""},
		{"anchored name", nil, []string{"Preview"}, .2, .26, good, ""},
		{"weak coverage with competition", nil, nil, .31, .12, good, ""},
		{"weak coverage without competition", nil, nil, .25, .12, good, "a"},
	} {
		q.Files, q.Symbols = tc.files, tc.symbols
		scores := map[string]float64{"a": .32, "b": tc.competitor}
		docs := map[string]textEvidence{"a": {coverage: tc.coverage, shortText: note}}
		sem := &semanticHits{matches: map[string]semanticEvidence{"a": {cosine: .40, vector: tc.vector}}}
		m := textMatches{ranks: map[string]textRank{"a": {semantic: .28}, "b": {semantic: tc.competitor}}}
		if got := m.corroboratedNote(q, scores, docs, sem); got != tc.want {
			t.Errorf("%s: selected %q, want %q", tc.name, got, tc.want)
		}
	}
}
