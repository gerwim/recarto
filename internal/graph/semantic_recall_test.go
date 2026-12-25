package graph

import (
	"testing"

	"github.com/gerwim/recarto/internal/parse"
)

func TestSemanticRecallFindsParaphrasedOperations(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	e := newTestEngine(t)
	const task = "How can I make the JSON parser complain about unexpected properties?"
	const doc = "Causes an error when decoding an object with keys that do not match any field."
	for path, src := range map[string]string{
		"encoding/json/stream.go":      "package json\ntype Decoder struct{}\n// DisallowUnknownFields " + doc + "\nfunc (d *Decoder) DisallowUnknownFields() {}\n",
		"encoding/json/stream.py":      "class Decoder:\n    def disallow_unknown_fields(self):\n        \"\"\"" + doc + "\"\"\"\n        pass\n",
		"encoding/json/stream.rs":      "pub struct Decoder;\nimpl Decoder {\n /// " + doc + "\n pub fn disallow_unknown_fields(&self) {} \n}",
		"encoding/json/stream.ts":      "class Decoder {\n/** " + doc + " */\n disallowUnknownFields(): void {}\n}",
		"encoding/json/stream_test.go": "package json\nfunc TestMakeJsonParserComplainAboutUnexpectedProperties() {}\n",
	} {
		indexGo(t, e, path, src)
	}
	for lang, want := range map[string]string{
		"go": "DisallowUnknownFields", "python": "disallow_unknown_fields", "rust": "disallow_unknown_fields", "typescript": "disallowUnknownFields",
	} {
		got, err := e.Search(t.Context(), "/wt", task, "", lang, 5)
		if err != nil || len(got) == 0 || got[0].Name != want || got[0].Language != lang || got[0].IsTest() {
			t.Errorf("%s: %v, %v, want %s first", lang, qualNames(got), err, want)
		}
	}

	// Paths, languages and explicit symbol kinds are hard filters.
	for _, check := range []struct{ kind, lang string }{{"", "java"}, {"class", "rust"}} {
		got, err := e.Search(t.Context(), "/wt", task, check.kind, check.lang, 5)
		if err != nil || len(got) > 0 {
			t.Errorf("%+v leaked: %v, %v", check, qualNames(got), err)
		}
	}
	got, err := e.SearchInFiles(t.Context(), "/wt", task, []string{"other.go"}, 5)
	if err != nil || len(got) > 0 {
		t.Errorf("path scope leaked: %v, %v", qualNames(got), err)
	}
	for _, mode := range []string{"fast", "0"} {
		t.Setenv("RECARTO_SEMANTIC", mode)
		got, err := e.Search(t.Context(), "/wt", task, "", "rust", 5)
		if err != nil || len(got) != 0 {
			t.Errorf("%s used stored documents: %v, %v", mode, qualNames(got), err)
		}
	}
}

func TestSemanticRecallRespectsExplicitTargets(t *testing.T) {
	for _, task := range []string{
		"How does `ParseFrame` handle trailing bytes?",
		"Which tests cover rejection of oversized frames?",
		"What calls ParseFrame when input ends?",
		"Where is ParseFrame defined?",
		"How does code in src/decoder.rs reject frames?",
	} {
		q := parseConcept(task)
		if plan := q.expansion(nil, contextualSimilarity); plan.documents || plan.passages || plan.calls {
			t.Errorf("expanded %q", task)
		}
	}
}

func TestSemanticPlacementPreservesGraphEvidence(t *testing.T) {
	hit := func(id string) *conceptHit {
		return &conceptHit{result: SearchResult{Path: "decode.rs", Name: id, NodeID: id, fileHash: "v1"}}
	}
	a, b, c, d := hit("a"), hit("b"), hit("c"), hit("d")
	d.behavior = &behaviorEvidence{scope: 3}
	stale := *c
	stale.result.fileHash = "v0"
	got := addSemantic([]*conceptHit{a, b, c, d}, []conceptHit{stale, *hit("d"), *a})
	if len(got) != 4 || got[0] != a || got[1] != b || got[2] != d || got[2].behavior.scope != 3 || got[3] != c {
		t.Fatalf("lost or moved a definition: %v", got)
	}
}

func TestSemanticPlacementKeepsAnImplementationOverARepeatedDeclaration(t *testing.T) {
	method := func(owner, name string) *conceptHit {
		id := owner + "." + name
		return &conceptHit{result: SearchResult{Path: "wire.ts", Kind: "method", Name: name,
			QualifiedName: id, NodeID: id, fileHash: "v1", form: parse.BodyCompound}}
	}
	first := method("Reader", "decode")
	other := method("Archive", "decode")
	other.result.Path = "archive.ts"
	last := method("Reply", "unpack")
	page := []*conceptHit{first, other, method("Parser", "parse"), method("Codec", "finish"), last}
	for _, tc := range []struct {
		name string
		edit func(*SearchResult)
		keep bool
	}{
		{"declaration", func(*SearchResult) {}, true},
		{"concrete", func(r *SearchResult) { r.form = parse.BodySimple }, false},
		{"other file", func(r *SearchResult) { r.Path = "input.ts" }, false},
		{"other revision", func(r *SearchResult) { r.fileHash = "v2" }, false},
		{"other kind", func(r *SearchResult) { r.Kind = "function" }, false},
		{"other method", func(r *SearchResult) { r.Name = "consume" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			contract := method("Decoder", "decode")
			contract.result.form = parse.BodyUnknown
			tc.edit(&contract.result)
			got := addSemantic(append([]*conceptHit(nil), page...), []conceptHit{*first, *other, *contract})
			if len(got) != 6 || got[0] != first || got[1] != other {
				t.Fatal("lost a candidate or moved a leading method")
			}
			if tc.keep && (got[4] != last || got[5].result.NodeID != contract.result.NodeID) ||
				!tc.keep && got[2].result.NodeID != contract.result.NodeID {
				t.Fatalf("unexpected placement of %s, last visible is %s", tc.name, got[4].result.NodeID)
			}
		})
	}
}

func TestSemanticShortlistBalancesVectorAndFieldMatches(t *testing.T) {
	r := newConceptRanker(conceptQuery{question: true, words: []string{"retry", "expired", "packet"}}, nil)
	hit := func(name string, score float64) conceptHit {
		return conceptHit{result: SearchResult{Name: name, Kind: "function", Score: score}}
	}
	test := hit("RetryExpiredPacket", .9)
	test.result.isTest = true
	hits := []conceptHit{test}
	for range semanticWindow {
		hits = append(hits, hit("Transmit", .7))
	}
	hits = append(hits, hit("Packet", .6), hit("RetryExpiredPacket", .5))
	top := r.semanticShortlist(hits)
	if len(top) != semanticWindow || top[0] != &hits[len(hits)-1] {
		t.Fatalf("missed the later field match in %d descriptions", len(top))
	}
	for i, h := range top[1:] {
		if h != &hits[i+1] {
			t.Fatalf("test, weak match or unstable tie at %d: %s", i+1, h.result.Name)
		}
	}
}

func TestSemanticCompanionsNeedIndependentSupport(t *testing.T) {
	r := newConceptRanker(conceptQuery{question: true, words: []string{"retry", "expired", "packet"}}, nil)
	main := &conceptHit{result: SearchResult{Name: "Retry"}}
	other := &conceptHit{result: SearchResult{Name: "Resend"}}
	hits := []*conceptHit{main, other}
	selectHits := func(anchored bool) []conceptHit {
		return r.selectSemantic(hits, []float32{1, 0}, [][]float32{{.6, .8}, {.41, .91}}, anchored, nil)
	}
	if got := selectHits(false); len(got) != 0 {
		t.Fatal("name-only match opened a page")
	}
	main.documentation = "requeue an expired packet"
	if got := selectHits(false); len(got) != 2 {
		t.Fatal("missing companion of confirmed answer")
	}
	if got := selectHits(true); len(got) != 1 || got[0].result.Name != "Retry" {
		t.Fatal("a weak companion could displace an existing search result")
	}
	// Independent lexical-window agreement or a strong documented
	// non-echo description can also confirm an unanchored hit.
	paraphrased := &conceptHit{result: SearchResult{NodeID: "n1", Name: "has_upper", form: parse.BodySimple}, documentation: "checks capital letters"}
	if got := r.selectSemantic([]*conceptHit{paraphrased}, []float32{1, 0}, [][]float32{{.56, .82}}, false, nil); len(got) != 1 {
		t.Fatalf("strong documented non-echo rejected: %v", got)
	}
	corroborated := &conceptHit{result: SearchResult{NodeID: "n2", Name: "suggest", form: parse.BodyCompound}, documentation: "packet help"}
	if got := r.selectSemantic([]*conceptHit{corroborated}, []float32{1, 0}, [][]float32{{.43, .90}}, false, map[string]bool{"n2": true}); len(got) != 1 {
		t.Fatalf("lexically corroborated semantic match rejected: %v", got)
	}
}

func TestFallbackForQuestionsWithoutALeadingSubject(t *testing.T) {
	const prompt = "During a transfer, does the checksum survive an interrupted upload?"
	q := parseConcept(prompt)
	for _, text := range []string{prompt, "Which algorithm chooses the nearest available worker?", "Can a worker retry a failed operation?", "Two items collided in the queue. Which worker handles the batch?"} {
		plan := parseConcept(text).expansion(nil, contextualSimilarity)
		if !plan.documents || !plan.passages || plan.calls || plan.policy != confirmedLocations {
			t.Errorf("%q: want independent confirmation, got %+v", text, plan)
		}
	}
	if plan := parseConcept("Two items collided in the queue. Where does the worker split the batch?").expansion(nil, contextualSimilarity); !plan.documents || !plan.passages || !plan.calls || plan.policy != confirmedLocations {
		t.Errorf("multi-sentence implementation question lost source comparison: %+v", plan)
	}
	lead := &conceptHit{result: SearchResult{Name: "Upload", Kind: "function"}}
	if p := q.expansion([]*conceptHit{lead}, contextualSimilarity); p.documents || p.passages || p.policy != declarationsOnly {
		t.Errorf("expanded despite a direct answer: %+v", p)
	}
	lead.result.Name = "Run"
	if p := q.expansion([]*conceptHit{lead}, contextualSimilarity); p.policy != additionalLocation {
		t.Errorf("want a supporting location: %+v", p)
	}
	for _, mode := range []semanticMode{lexicalOnly, wordSimilarity} {
		if p := q.expansion(nil, mode); p.documents || p.passages || p.policy != declarationsOnly {
			t.Errorf("changed lightweight search: %+v", p)
		}
	}
	if p := parseConcept("How do I create a time limited request?").expansion(nil, contextualSimilarity); !p.documents || p.passages {
		t.Errorf("usage question should stay on API search: %+v", p)
	}
}
