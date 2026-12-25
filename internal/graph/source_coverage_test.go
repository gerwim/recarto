package graph

import (
	"fmt"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/terms"
)

// Compare the source scan to scoring every word. Joined names, a
// one-letter prefix, acronym plurals, Unicode case folding and aliases
// all have to survive a cheap rejection before normalization.
func TestSourceCoverageAgreesWithAllWords(t *testing.T) {
	check := func(words []string, src string) {
		t.Helper()
		q := conceptQuery{words: words, explain: true}
		for _, model := range []*embedding.Model{nil, embedding.Default()} {
			r := newConceptRanker(q, model)
			var want bodyMatch
			for _, raw := range terms.IndexWords(src) {
				if len(raw) < 2 || len(raw) > 64 {
					continue
				}
				word := strings.ToLower(terms.SingularAcronym(raw))
				if graphFiller(word) {
					continue
				}
				scores := r.word(word)
				for i := range words {
					if scores[i] >= .75 {
						want.words |= 1 << i
						want.frequency[i]++
					}
				}
			}
			got := r.matchSource([]byte(src))
			if got.words != want.words || got.frequency != want.frequency {
				t.Fatalf("words=%v model=%t source=%q: got %v, want %v", words, model != nil, src, got, want)
			}
		}
	}
	check([]string{"retry", "payment", "user", "id"}, "retryPayment userID UserIDs userid RETRIES payments refunded")
	check([]string{"x", "coordinate", "utf8", "xml"}, "xcoordinate coordinates UTF8 XMLs parseXML2")
	check([]string{"kernel", "镜像", "äpfel", "iota"}, "Kernel KERNEL 镜像 Äpfel ÄPFEL İota")
	check([]string{"reserve", "verify", "load", "v2"}, "Reservation verification verified loaders V2 v20")
	for term, names := range graphSynonyms {
		check([]string{term}, strings.Join(names, " ")+" "+strings.ToUpper(strings.Join(names, " ")))
	}
}

func TestWordCoverageMatchesFullScores(t *testing.T) {
	q := parseConcept("How does the engine retry failed payments after upstream network timeouts?")
	for _, model := range []*embedding.Model{nil, embedding.Default()} {
		r := newConceptRanker(q, model)
		for range 2 {
			for _, w := range []string{"retry", "retries", "failed", "failure", "fee", "payment", "networktimeouts", "connection", "upstream", "unrelated"} {
				var want topicWords
				scores := r.word(w)
				for i, score := range scores[:len(r.words)] {
					if score >= .75 {
						want |= 1 << i
					}
				}
				if got := r.wordCoverage(w); got != want {
					t.Errorf("%s matched %b, want %b", w, got, want)
				}
			}
		}
		if model == nil && (len(r.scores) != 0 || len(r.lexical) == 0) {
			t.Fatal("lexical matches kept full scores")
		}
		if model != nil && (len(r.scores) == 0 || len(r.lexical) != 0) {
			t.Fatal("semantic matches duplicated in lexical cache")
		}
	}
}

func BenchmarkSourceCoverage(b *testing.B) {
	q := parseConcept("How does the engine retry failed payments after upstream network timeouts?")
	var text strings.Builder
	for i := range 256 {
		fmt.Fprintf(&text, "func processPayment%d(ctx Context){ if err := service%d.Submit(ctx); shouldRetry(err) { pending.Add(err) } }\n", i, i)
	}
	src := []byte(text.String())
	b.ReportAllocs()
	b.SetBytes(int64(len(src)))
	for b.Loop() {
		r := newConceptRanker(q, nil)
		if r.matchSource(src).words.count() < 2 {
			b.Fatal("expected repeated matches")
		}
	}
}

func TestImplementationScoreIsIndependentOfEarlierBodies(t *testing.T) {
	q := parseConcept("How does the server handle image uploads?")
	model := embedding.Default()
	newRanking := func() sourceRanking {
		return newConceptRanker(q, model).sourceRanking(combineRankings, true)
	}
	score := func(r sourceRanking, text string) float64 {
		t.Helper()
		h := conceptHit{result: SearchResult{Name: "uploadImage", QualifiedName: "Server.uploadImage", Kind: "function"}}
		src := []byte(text)
		if !r.score(&h, src, 1).direct {
			t.Fatal("expected a direct implementation")
		}
		clear(src) // The checkout reader reuses its buffer.
		return h.result.Score
	}
	var large strings.Builder
	large.WriteString("uploadImage(server)")
	for i := range 300 {
		fmt.Fprintf(&large, " frame%d", i)
	}
	r := newRanking()
	for _, text := range []string{large.String(), "server.upload(image)", "uploadImage(IPv4, 镜像, IDs)", large.String()} {
		if got, want := score(r, text), score(newRanking(), text); got != want {
			t.Fatalf("reused score = %v, fresh score = %v", got, want)
		}
	}
}

func BenchmarkRankImplementations(b *testing.B) {
	q := parseConcept("How does the server handle image uploads?")
	model := embedding.Default()
	var bodies [][]byte
	for i := range 64 {
		var s strings.Builder
		fmt.Fprintf(&s, "func uploadImage%d(ctx Context){\n", i)
		for j := range 1 + i%24 {
			fmt.Fprintf(&s, "if part%d := server.ReadPart(ctx); part%d != nil { storage.Submit(ctx, part%d) }\n", j, j, j)
		}
		s.WriteString("}\n")
		bodies = append(bodies, []byte(s.String()))
	}
	b.ReportAllocs()
	for b.Loop() {
		ranking := newConceptRanker(q, model).sourceRanking(combineRankings, true)
		for _, body := range bodies {
			h := conceptHit{result: SearchResult{Name: "uploadImage", QualifiedName: "Server.uploadImage", Kind: "function"}}
			if !ranking.score(&h, body, 1).direct {
				b.Fatal("implementation did not qualify")
			}
		}
	}
}
