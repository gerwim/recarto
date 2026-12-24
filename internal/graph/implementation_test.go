package graph

import (
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/parse"
)

func TestImplementationRankingRequiresIndependentWordEvidence(t *testing.T) {
	q := parseConcept("How does the server handle image uploads?")
	for _, model := range []*embedding.Model{nil, embedding.Default()} {
		r := newConceptRanker(q, model)
		for _, tc := range []struct {
			name, code     string
			form           parse.BodyForm
			anchored, want bool
		}{
			{"uploadImage", "uploadImage()", parse.BodySimple, true, false},
			{"push", "upload(photo)", parse.BodyCompound, true, false},
			{"push", "upload(image)", parse.BodyCompound, false, false},
			{"push", "upload(image)", parse.BodyCompound, true, false}, // no supporting scope
			{"image", "upload(data)", parse.BodyCompound, true, true},
			{"push", "server.upload(image)", parse.BodyCompound, false, true},
		} {
			h := conceptHit{result: SearchResult{Name: tc.name, QualifiedName: tc.name, Kind: "function", form: tc.form}}
			rank := r.sourceRanking(combineRankings, tc.anchored)
			if got := rank.score(&h, []byte(tc.code), 1).direct; got != tc.want {
				t.Errorf("model=%t %s %q anchored=%t got %t", model != nil, tc.name, tc.code, tc.anchored, got)
			}
		}
	}
}

func TestImplementationRankRewardsCoverageOverRepetition(t *testing.T) {
	q := parseConcept("How does the server handle image uploads?")
	r := newConceptRanker(q, embedding.Default()).sourceRanking(combineRankings, true)
	score := func(code string) float64 {
		h := conceptHit{result: SearchResult{Name: "upload", QualifiedName: "upload", Kind: "function", form: parse.BodyCompound}}
		if !r.score(&h, []byte(code), 1).direct {
			t.Fatalf("missing candidate for %q", code)
		}
		return h.result.Score
	}
	central := score("server.handle(image); upload(image);")
	repeated := score(strings.Repeat("upload(image);", 500))
	if central <= repeated {
		t.Fatalf("central=%v repeated=%v", central, repeated)
	}
}

func TestImplementationFusionPreservesLeadingAPIsAndDistinctFiles(t *testing.T) {
	method := func(id, path string) conceptHit {
		return conceptHit{result: SearchResult{NodeID: id, Path: path, Name: "show", QualifiedName: "View.show", fileHash: "v1", Kind: "method"}}
	}
	a, b, c := method("primary", "a"), method("secondary", "b"), method("unrelated", "c")
	extra := []conceptHit{method("body", "d"), method("overload", "a"), method("unrelated", "c")}
	ranked := fuseSources([]*conceptHit{&a, &b, &c}, extra, sourceFusion{preserve: 2, offset: 2, weight: 1})
	if len(ranked) != 4 || ranked[0] != &a || ranked[1] != &b || ranked[2] != &c || ranked[3] != &extra[0] {
		t.Fatalf("first two or graph agreement lost: %+v", ranked)
	}
	for i, h := range ranked {
		if h.result.Score != 1/float64(1+i) {
			t.Errorf("score[%d]=%v", i, h.result.Score)
		}
	}
}

func TestCoverImplementationsPreservesDefinitionsAndEvidence(t *testing.T) {
	hit := func(id, name string, form parse.BodyForm, scope topicWords) *conceptHit {
		r := SearchResult{NodeID: id, Name: name, QualifiedName: id + "." + name, Path: id, Language: "rust", Kind: "method", form: form}
		b := &behaviorEvidence{node: newOverviewNode(r, topicInName), name: 1, scope: scope}
		return &conceptHit{result: r, behavior: b}
	}
	wrapper := hit("wrapper", "read", parse.BodySimple, 3)
	platform := hit("platform", "read", parse.BodyCompound, 5)
	otherLang := hit("other", "read", parse.BodyCompound, 7)
	otherLang.result.Language = "go"
	actual := hit("actual", "read", parse.BodyCompound, 7)
	duplicate := hit("duplicate", "read", parse.BodySimple, 1)
	documented := hit("documented", "read", parse.BodySimple, 1)
	documented.behavior.doc = 8
	unrelated := hit("unused", "extract", parse.BodyCompound, 8)
	linked := hit("linked", "extract", parse.BodyCompound, 8)
	edges := []overviewCall{{target: platform.result.NodeID, confidence: 1}, {target: linked.result.NodeID, confidence: .45}}
	actual.behavior.node.calls = slices.Clone(edges)
	generated := hit("generated", "read", parse.BodyCompound, 15)
	generated.priority = 2
	hits := []*conceptHit{wrapper, platform, otherLang, actual, duplicate, documented, unrelated, linked, generated}
	coverImplementations(hits)
	want := []*conceptHit{actual, linked, platform, otherLang, documented, unrelated, wrapper, duplicate, generated}
	if !slices.Equal(hits, want) {
		for i, h := range hits {
			t.Logf("%d: %s, want %s", i, h.result.NodeID, want[i].result.NodeID)
		}
		t.Fatal("wrong implementation ordering")
	}
	calls := actual.behavior.node.calls
	if len(calls) != 2 || calls[1].confidence != .45 || len(wrapper.behavior.node.calls) > 0 {
		t.Fatal("a link was transferred or upgraded")
	}
}

func TestLeadingDeclarationsKeepsCloseAlternatives(t *testing.T) {
	var ranked []*conceptHit
	for _, score := range []float64{2, 1.9, 1.81, 1.7, 1.6} {
		ranked = append(ranked, &conceptHit{result: SearchResult{Score: score}})
	}
	for n := range len(ranked) + 1 {
		if got := leadingDeclarations(ranked[:n]); got != min(3, n) {
			t.Errorf("%d declarations, preserved %d", n, got)
		}
	}
	ranked[2].priority = 1
	if n := leadingDeclarations(ranked); n != 2 {
		t.Fatalf("protected lower priority result: %d", n)
	}
}

func TestImplementationFusionBreaksTiesInsideLeadingGroup(t *testing.T) {
	hit := func(name string) *conceptHit {
		return &conceptHit{result: SearchResult{Name: name, NodeID: name, Path: "api.rs", fileHash: "v1"}}
	}
	a, b, c, d, e := hit("a"), hit("b"), hit("c"), hit("d"), hit("e")
	// The strongest body is outside the leading group. Inside it, d
	// should overtake c without displacing either original leader.
	found := fuseSources([]*conceptHit{a, b, c, d, e}, []conceptHit{*e, *d, *b}, sourceFusion{preserve: 4, offset: 2, weight: 1})
	for i, want := range []*conceptHit{a, b, d, c, e} {
		if found[i] != want {
			t.Errorf("rank %d: want %s, got %s", i+1, want.result.Name, found[i].result.Name)
		}
	}
}

func TestFusionPromotesASpecificOperationWithIndependentSupport(t *testing.T) {
	q := parseConcept("Where does the gateway validate message headers?")
	order := sourceFusion{preserve: 2, offset: 2, weight: 1, lexical: newConceptRanker(q, nil)}
	hit := func(id, name string) *conceptHit {
		return &conceptHit{result: SearchResult{NodeID: id, fileHash: "version", Kind: "function", Name: name, QualifiedName: name, Path: id + ".go"}}
	}
	for _, tc := range []struct {
		name, lead, candidate string
		change                func(*conceptHit)
		promote               bool
	}{
		{"same implementation", "Validate", "ValidateHeaders", nil, true},
		{"strong declaration", "ValidateMessage", "ValidateHeaders", nil, false},
		{"one matching word", "Validate", "CheckHeaders", nil, false},
		{"other overload", "Validate", "ValidateHeaders", func(h *conceptHit) { h.result.NodeID = "other" }, false},
		{"changed file", "Validate", "ValidateHeaders", func(h *conceptHit) { h.result.fileHash = "other" }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b, c := hit("a", tc.lead), hit("b", "Message"), hit("c", tc.candidate)
			src := *c
			if tc.change != nil {
				tc.change(&src)
			}
			got := fuseSources([]*conceptHit{a, b, c}, []conceptHit{src}, order)
			want := []*conceptHit{a, b, c}
			if tc.promote {
				want = []*conceptHit{c, a, b}
			}
			if !slices.Equal(got, want) {
				t.Fatalf("got %s, %s, %s", got[0].result.NodeID, got[1].result.NodeID, got[2].result.NodeID)
			}
		})
	}
}
