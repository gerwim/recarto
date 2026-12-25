package graph

import (
	"fmt"
	"slices"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
)

func TestLexicalConcepts(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e := newTestEngine(t)
	indexGo(t, e, "shop.go", `package shop
func RetryPayment() {}
func CapturePayment() {}
func DeleteFile() {}
func DeleteAccount() {}
func PushElement() {}
func StripPrefix() {}
func ComputeTravelTime() {}
func ReadAll() {}
func Read() {}
func TrimSpace() {}
`)
	indexGo(t, e, "collections.py", "def deepcopy(value):\n    return value\n")
	for _, tc := range []struct{ query, target string }{
		{"Which method retries failed payments?", "RetryPayment"},
		{"Where do we delete a file?", "DeleteFile"},
		{"Where is an account removed?", "DeleteAccount"},
		{"Which function appends an item?", "PushElement"},
		{"How do we remove a prefix?", "StripPrefix"},
		{"Which function reads all bytes?", "ReadAll"},
		{"Which function calculates travel time?", "ComputeTravelTime"},
		{"Which routine trims whitespace?", "TrimSpace"},
		{"How do we make a deep copy?", "deepcopy"},
	} {
		got, err := e.Search(t.Context(), "/wt", tc.query, "", "", 5)
		if err != nil || len(got) == 0 || got[0].Name != tc.target {
			t.Errorf("%q got %v, %v, want %s first", tc.query, qualNames(got), err, tc.target)
		}
	}
}

func TestSuppressUnrelatedQuestionTerms(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "terminal.go", "package terminal\nfunc Screen() {}\n")
	indexGo(t, e, "core.go", "package core\nfunc RefreshPrice() {}\n")
	for _, semantic := range []string{"0", "1"} {
		t.Setenv("RECARTO_SEMANTIC", semantic)
		for _, q := range []string{
			"Where do we adjust the brightness of a screen?",
			"Where do we refresh the price of an international airline ticket?",
		} {
			hits, err := e.Search(t.Context(), "/wt", q, "", "", 5)
			if err != nil || len(hits) != 0 {
				t.Errorf("semantic=%s %q got %v, %v", semantic, q, qualNames(hits), err)
			}
		}
	}
}

func TestPluralAcronyms(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e := newTestEngine(t)
	indexGo(t, e, "cache.go", `package cache
func LookupUserID() {}
func LookupUserDs() {}
func RewriteURLs() {}
`)
	for question, want := range map[string]string{
		"Where do we lookup user IDs?":   "LookupUserID",
		"Which function rewrites a URL?": "RewriteURLs",
	} {
		hits, err := e.Search(t.Context(), "/wt", question, "", "", 5)
		if err != nil || len(hits) == 0 || hits[0].Name != want {
			t.Errorf("%q got %v, %v, want %s first", question, qualNames(hits), err, want)
		}
	}
	if got := matchTopic("URLs", "", "\x01URLs\x02", ""); got != topicExact {
		t.Errorf("lost literal FTS spelling for plural acronym: %v", got)
	}
}

func TestGraphContentWords(t *testing.T) {
	q := parseConcept("Which function reads all files?")
	if !slices.Equal(q.words, []string{"reads", "all", "files"}) {
		t.Errorf("terms = %v", q.words)
	}
}

func BenchmarkConceptRanker(b *testing.B) {
	hits := make([]conceptHit, conceptWindow)
	for i := range hits {
		h := &hits[i]
		h.result = SearchResult{Name: fmt.Sprintf("RetryPayment%d", i), QualifiedName: fmt.Sprintf("shop.Worker.RetryPayment%d", i), Kind: "method", Score: 1}
		h.declaration = "func retry payment id int state string"
		h.location = "src shop accounting"
		h.documentation = fmt.Sprintf("Attempts to retry failed payments after an outage from the upstream provider in shard%d", i)
	}
	q := parseConcept("Which worker retries payments when the upstream provider fails?")
	model := embedding.Default()
	b.ReportAllocs()
	for b.Loop() {
		r := newConceptRanker(q, model)
		for i := range hits {
			if r.score(&hits[i], 1).score == 0 {
				b.Fatal("expected a matching symbol")
			}
		}
	}
}

func TestInflectionsAreBounded(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"pay", "payments", false},
		{"retry", "retries", true},
		{"cookies", "cookie", true},
		{"movie", "movies", true},
		{"policies", "policy", true},
		{"copied", "copy", true},
		{"tried", "try", true},
		{"process", "processes", true},
		{"save", "saving", true},
		{"string", "strings", true},
		{"booking", "bookings", true},
		{"embedding", "embeddings", true},
		{"update", "updated", true},
		{"writes", "writing", true},
		{"cache", "caches", true},
		{"risk", "risky", false},
		{"rat", "rate", false},
		{"status", "stat", false},
		{"analysis", "analysi", false},
		{"go", "gos", false},
	} {
		if sameInflection(tc.a, tc.b) != tc.want || sameInflection(tc.b, tc.a) != tc.want {
			t.Errorf("inflection %q / %q: want %v both ways", tc.a, tc.b, tc.want)
		}
	}
	if !slices.Contains(codeAliases("calculating"), "compute") || !slices.Contains(codeAliases("modified"), "change") {
		t.Error("an inflected action should find its ordinary code alias")
	}
}

func TestJoinedTermsRequireAdjacentWords(t *testing.T) {
	for _, tc := range []struct {
		phrase string
		covers bool
	}{
		{"deep copy", true},
		{"deep local copy", false},
		{"copy deep", false},
	} {
		r := newConceptRanker(parseConcept(tc.phrase), nil)
		scores := r.word("deepcopy")
		if got := scores[0] > .9 && scores[1] > .9; got != tc.covers {
			t.Errorf("%q got coverage %v", tc.phrase, scores)
		}
	}
}
