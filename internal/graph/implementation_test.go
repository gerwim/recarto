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
			if tc.form == parse.BodyCompound && h.behavior != nil && h.behavior.expression != 0 {
				t.Error("overrode a more specific implementation using a multi-statement body")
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

func TestImplementationCanReachPastAFullPageOfNearTies(t *testing.T) {
	for _, tc := range []struct {
		name, version, path string
		priority            int
		want                string
	}{
		{"same definition", "v1", "settings.rs", 0, "apply"},
		{"unrelated file", "v1", "sample.rs", 0, "optionE"},
		{"changed definition", "v2", "settings.rs", 0, "optionE"},
		{"test helper", "v1", "settings.rs", 1, "optionE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lexical []*conceptHit
			for i, name := range []string{"optionA", "optionB", "optionC", "optionD", "optionE", "optionF", "apply"} {
				lexical = append(lexical, &conceptHit{result: SearchResult{
					NodeID: name, Name: name, Path: "settings.rs", fileHash: "v1", Score: 1 - .01*float64(i),
				}})
			}
			target := lexical[len(lexical)-1]
			target.result.Path = tc.path
			target.result.Score = .5
			target.priority = tc.priority
			source := *target
			source.result.fileHash = tc.version
			order := sourceFusion{preserve: leadingDeclarations(lexical), offset: 2, weight: 1}
			got := fuseSources(lexical, []conceptHit{source}, order)
			for i, want := range []string{"optionA", "optionB", "optionC", "optionD", tc.want} {
				if got[i].result.Name != want {
					t.Errorf("at rank %d wanted %s, got %s", i+1, want, got[i].result.Name)
				}
			}
		})
	}
}

func TestImplementationCanReachPastContractInterfacePage(t *testing.T) {
	var lexical []*conceptHit
	for i, name := range []string{"getTimeout", "setTimeout", "getMax", "setMax", "getIdle", "setIdle"} {
		lexical = append(lexical, &conceptHit{result: SearchResult{
			NodeID: "iface-" + name, Name: name, Kind: "method", Path: "ConfigMXBean.java",
			fileHash: "v1", Score: 1 - .01*float64(i), form: parse.BodyUnknown,
		}})
	}
	lexical = append(lexical,
		&conceptHit{result: SearchResult{
			NodeID: "impl-getTimeout", Name: "getTimeout", Kind: "method", Path: "Config.java",
			fileHash: "v1", Score: .6, form: parse.BodySimple,
		}},
		&conceptHit{result: SearchResult{
			NodeID: "impl-validate", Name: "validateNumerics", Kind: "method", Path: "Config.java",
			fileHash: "v1", Score: .5, form: parse.BodyCompound,
		}},
	)
	source := *lexical[len(lexical)-1]
	order := sourceFusion{preserve: leadingDeclarations(lexical), offset: 2, weight: 1}
	got := fuseSources(lexical, []conceptHit{source}, order)
	if got[questionPage-1].result.Name != "validateNumerics" {
		t.Fatalf("rank %d = %s, want validateNumerics", questionPage, got[questionPage-1].result.Name)
	}
}

func TestImplementationCanReachPastOverloadSignaturePageForSameFileWorker(t *testing.T) {
	var lexical []*conceptHit
	for i := range 5 {
		form := parse.BodyUnknown
		if i == 4 {
			form = parse.BodySimple
		}
		lexical = append(lexical, &conceptHit{result: SearchResult{
			NodeID: "sig-" + string(rune('a'+i)), Name: "truncate", Kind: "function",
			Path: "truncate.ts", fileHash: "v1", Score: 1 - .01*float64(i), form: form,
		}})
	}
	worker := conceptHit{result: SearchResult{
		NodeID: "worker", Name: "truncateImplementation", Kind: "function",
		Path: "truncate.ts", fileHash: "v1", form: parse.BodyCompound,
	}}
	order := sourceFusion{preserve: leadingDeclarations(lexical), offset: 2, weight: 1}
	got := fuseSources(lexical, []conceptHit{worker}, order)
	if got[questionPage-1].result.Name != "truncateImplementation" {
		t.Fatalf("rank %d = %s, want truncateImplementation", questionPage, got[questionPage-1].result.Name)
	}
}

func TestCoverImplementationsKeepsMatchedExpression(t *testing.T) {
	// One expression can make the requested decision itself, even when
	// a longer method with the same name is ranked first.
	query := parseConcept("How does the server validate a token before expiration?")
	ranking := newConceptRanker(query, nil).sourceRanking(combineRankings, true)
	for _, tc := range []struct {
		name, version, body string
		keep                bool
	}{
		{"decision", "v1", "return token.expiration > now()", true},
		{"different revision", "v0", "return token.expiration > now()", false},
		{"forwarder", "v1", "return other.validate(token)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			method := func(id, name string, form parse.BodyForm) conceptHit {
				r := SearchResult{NodeID: id, Path: id + ".rs", Name: name, QualifiedName: "Token." + name, Language: "rust", Kind: "method", form: form, fileHash: "v1"}
				h := conceptHit{result: r}
				h.behavior = ranking.lexical.describe(&h)
				return h
			}
			primary := method("primary", "validate", parse.BodyCompound)
			short := method("short", "validate", parse.BodySimple)
			other := method("other", "check", parse.BodyCompound)
			p := method("short", "validate", parse.BodySimple)
			p.result.fileHash = tc.version
			if !ranking.score(&p, []byte(tc.body), 1).direct {
				t.Fatal("expected a direct body match")
			}
			hits := fuseSources([]*conceptHit{&primary, &short, &other}, []conceptHit{primary, p}, sourceFusion{offset: 1, weight: 1})
			coverImplementations(hits)
			if (hits[1] == &short) != tc.keep {
				t.Errorf("wrong order after combining declarations and implementations: %s, %s, %s", hits[0].result.NodeID, hits[1].result.NodeID, hits[2].result.NodeID)
			}
		})
	}
}
