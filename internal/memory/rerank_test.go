package memory

import (
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
)

func TestIsolatedNoteNeedsClearSupport(t *testing.T) {
	const hint = "what happens after losing a connection"
	prose := RecallQuery{TaskHint: hint}
	for _, tc := range []struct {
		name   string
		q      RecallQuery
		scores map[string]float64
		want   string
	}{
		{"one clear candidate", prose, map[string]float64{"a": .36, "b": .21}, "a"},
		{"no comparison", prose, map[string]float64{"a": .36}, ""},
		{"weak", prose, map[string]float64{"a": .34, "b": .26}, ""},
		{"competing note", prose, map[string]float64{"a": .39, "b": .31}, ""},
		{"tie", prose, map[string]float64{"a": .36, "b": .36}, ""},
		{"symbol", RecallQuery{TaskHint: hint, Symbols: []string{"Client"}}, map[string]float64{"a": .36, "b": .21}, ""},
		{"file", RecallQuery{TaskHint: hint, Files: []string{"client.cc"}}, map[string]float64{"a": .36, "b": .21}, ""},
		{"literal", RecallQuery{TaskHint: "why did WriteStream return 403?"}, map[string]float64{"a": .36, "b": .21}, ""},
	} {
		if got := isolatedNote(tc.q, tc.scores); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestIsolatedNoteDoesNotReleaseOtherMatches(t *testing.T) {
	for _, tc := range []struct {
		sim  float64
		want bool
	}{
		{.32, false}, // even with a large relative keyword boost
		{.36, true},
	} {
		scores := map[string]float64{"a": .37, "b": .21}
		docs := map[string]textEvidence{"a": {coverage: .05, shortText: "socket disconnect"}}
		sem := &semanticHits{matches: map[string]semanticEvidence{"a": {cosine: .40, vector: embedding.Default().Embed("socket disconnect")}}}
		candidate := textRank{lexical: .15, semantic: tc.sim}
		m := textMatches{ranks: map[string]textRank{"a": candidate, "b": {lexical: .31}}}
		m.keepIsolated(RecallQuery{TaskHint: "how is the connection closed"}, scores, docs, sem)
		if m.related != tc.want || (tc.want && (len(m.ranks) != 1 || m.ranks["a"] != candidate)) || (!tc.want && len(m.ranks) != 0) {
			t.Errorf("semantic %.2f: got %+v", tc.sim, m)
		}
	}
}

func TestRelativeKeywordBoostRequiresCoverage(t *testing.T) {
	m := textMatches{ranks: map[string]textRank{"sparse": {}, "close": {}}}
	lex := []LexResult{{ID: "sparse", Score: 1}, {ID: "close", Score: .5}}
	docs := map[string]textEvidence{"sparse": {coverage: .05}, "close": {coverage: .5}}
	c := map[string]float64{"sparse": .5, "close": .5}
	m.rerank(12, lex, &semanticHits{}, c, docs, true)
	for id, want := range map[string]float64{"sparse": .015, "close": .06} {
		boost := m.ranks[id].lexical - docs[id].lexicalScore()
		if boost < want-1e-10 || boost > want+1e-10 {
			t.Errorf("%s: boost = %g, want %g", id, boost, want)
		}
	}
}

func TestUnmatchedQuestionRequiresAnotherDetail(t *testing.T) {
	for _, tc := range []struct{ hint, doc, want string }{
		{"How do we calculate storage costs?", "storage quota", "How do we calculate costs?"},
		{"How is a calendar exported?", "exported CALENDAR", ""},
		{"When is a token refreshed?", "renew credentials", "When is a token refreshed?"},
		{"What color is résumé text?", "resume layout", "What color is text?"},
		{"Which process updates the file?", "local process updates", ""},
	} {
		if got := unmatchedQuestion(tc.hint, tc.doc); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.hint, got, tc.want)
		}
	}
}

func TestIsolatedNoteNeedsMoreThanSubject(t *testing.T) {
	const hint = "How do we calculate storage costs?"
	const doc = "storage limits"
	rest := embedding.Default().Embed("How do we calculate costs?")
	unrelated := make([]float32, len(rest))
	for i, x := range rest {
		unrelated[i] = -x
	}
	if !(semanticEvidence{cosine: .4, vector: rest}).supportsRemainder(hint, doc, contextItemFloor) {
		t.Error("lost independently supported detail")
	}
	for _, e := range []semanticEvidence{{cosine: .4, vector: unrelated}, {cosine: .4}, {cosine: .4, vector: []float32{1}}} {
		if e.supportsRemainder(hint, doc, contextItemFloor) {
			t.Error("accepted a subject-only match")
		}
	}
}
