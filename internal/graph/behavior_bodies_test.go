package graph

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/parse"
)

func TestBehaviorShowsImplementationForDocumentedOverload(t *testing.T) {
	const code = `// Calculates shipping price from weight and distance.
export function shippingPrice(weight: number, distance: number): number;
export function shippingPrice(a: number, b: number) {
  return a * b
}
`
	e, wt := indexedWorktree(t, map[string][]byte{"cost.ts": []byte(code)})
	for _, mode := range []string{"0", "fast", "1"} {
		t.Setenv("RECARTO_SEMANTIC", mode)
		rs, err := e.Search(t.Context(), wt, "How does shipping price use weight and distance?", "", "", 5)
		if err != nil || len(rs) != 1 || rs[0].Line != 3 {
			t.Fatalf("mode %s: got %+v, %v", mode, rs, err)
		}
		defs, _, err := e.ReadEvidence(t.Context(), wt, rs, MaxEvidenceBytes)
		if err != nil || !strings.Contains(defs[rs[0].Ref()].Text, "return a * b") {
			t.Fatalf("mode %s: missing body: %v, %v", mode, defs, err)
		}
	}
	// Exact navigation must still expose the separate overloads.
	all, err := e.TaskSymbols(t.Context(), wt, TaskHints{Names: []string{"shippingPrice"}}, 4)
	if err != nil || len(all) != 2 {
		t.Fatalf("exact symbols: %+v, %v", all, err)
	}
}

func TestBehaviorOverloadsKeepTheirScopeAndEdges(t *testing.T) {
	method := func(id, lang string, form parse.BodyForm, scope topicWords) conceptHit {
		r := SearchResult{NodeID: id, Language: lang, Path: id, Name: "submit", QualifiedName: "Queue.submit", Kind: "method", form: form}
		b := &behaviorEvidence{node: newOverviewNode(r, topicInName), name: 1, scope: scope}
		b.node.calls = []overviewCall{{target: id + "-only"}}
		return conceptHit{result: r, behavior: b}
	}
	for _, tc := range []struct {
		name     string
		lang     string
		scope    topicWords
		multiple bool
		want     string
	}{
		{"same scope", "kotlin", 3, false, "body"},
		{"with additional scope", "kotlin", 7, false, "body"},
		{"different platform", "kotlin", 5, false, "signature"},
		{"different language", "java", 3, false, "signature"},
		{"multiple possible bodies", "kotlin", 3, true, "signature"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hits := []conceptHit{method("signature", "kotlin", parse.BodyUnknown, 3), method("body", tc.lang, parse.BodySimple, tc.scope)}
			hits[0].result.Score = 9
			if tc.multiple {
				hits = append(hits, method("other", "kotlin", parse.BodyCompound, 3))
			}
			compareBodies(hits)
			page := shortlistBehavior([]*conceptHit{&hits[0], &hits[1]})
			if len(page) != 1 || page[0].result.NodeID != tc.want || page[0].result.Score != 9 || page[0].behavior.node.calls[0].target != tc.want+"-only" {
				t.Fatalf("got %+v", page)
			}
			if hits[1].result.Score != 0 {
				t.Error("shortlisting changed a different candidate")
			}
		})
	}
}

func TestBehaviorComparesOnlyPeersWithSeparateScope(t *testing.T) {
	op := func(name string, form parse.BodyForm, scope topicWords) conceptHit {
		r := SearchResult{Name: name, QualifiedName: name, Language: "test", Kind: "function", form: form}
		return conceptHit{result: r, behavior: &behaviorEvidence{node: newOverviewNode(r, topicInName), name: 1, scope: scope}}
	}
	for _, tc := range []struct {
		scope topicWords
		first parse.BodyForm
		want  [3]int
	}{
		{3, parse.BodyUnknown, [3]int{-1, 0, 1}},
		{3, parse.BodySimple, [3]int{}},  // a concise body is valid
		{1, parse.BodyUnknown, [3]int{}}, // no independent scope
	} {
		hits := []conceptHit{op("a", tc.first, tc.scope), op("b", parse.BodySimple, tc.scope), op("c", parse.BodyCompound, tc.scope)}
		compareBodies(hits)
		for i, h := range hits {
			if got := h.behavior.bodySignal; got != tc.want[i] {
				t.Errorf("scope %v, form %v: got %d for %d, want %d", tc.scope, tc.first, got, i, tc.want[i])
			}
		}
	}
}

func TestBehaviorPrefersAForwardingTargetOnlyWithIndependentSupport(t *testing.T) {
	operation := func(id string, form parse.BodyForm) *behaviorEvidence {
		r := SearchResult{NodeID: id, Path: "codec", Name: "encode", Kind: "function", form: form}
		return &behaviorEvidence{name: 1, scope: 3, node: newOverviewNode(r, topicInName)}
	}
	for _, tc := range []struct {
		name   string
		change func(*behaviorEvidence, *behaviorEvidence)
	}{
		{"multiple statements", func(a, b *behaviorEvidence) { a.node.result.form = parse.BodyCompound }},
		{"another wrapper", func(a, b *behaviorEvidence) { b.node.result.form = parse.BodySimple }},
		{"different action", func(a, b *behaviorEvidence) { b.node.result.Name = "write" }},
		{"generic action", func(a, b *behaviorEvidence) { a.scope, b.scope = 1, 1 }},
		{"specific scope", func(a, b *behaviorEvidence) { a.scope |= 4 }},
		{"specific rule", func(a, b *behaviorEvidence) { a.doc |= 4 }},
		{"weak external", func(a, b *behaviorEvidence) { b.node.result.Path = "other" }},
		{"multiple sites", func(a, b *behaviorEvidence) { a.node.calls[0].additional = []MatchedCall{{Line: 3}} }},
		{"other targets", func(a, b *behaviorEvidence) { a.node.calls = append(a.node.calls, overviewCall{target: "third"}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := operation("source", parse.BodySimple), operation("target", parse.BodyCompound)
			a.node.calls = []overviewCall{{target: "target", confidence: .45}}
			index := behaviorIndex{"source": a, "target": b}
			if got := index.implementation(a); got != b {
				t.Fatal("lost direct implementation")
			}
			tc.change(a, b)
			if got := index.implementation(a); got != nil {
				t.Error("overrode a distinct operation")
			}
		})
	}
}

func TestBehaviorCreditsAnIndependentReceiverPhrase(t *testing.T) {
	lex := newConceptRanker(conceptQuery{words: []string{"binary", "frame", "codec", "read", "write"}, explain: true}, nil)
	for _, tc := range []struct {
		qualified string
		form      parse.BodyForm
		want      int
	}{
		{"lib.BinaryFrameCodec.read", parse.BodyCompound, 3},
		{"lib.FrameCodec.write", parse.BodyCompound, 2},
		{"lib.Codec.read", parse.BodyCompound, 0},         // only one independent word
		{"lib.CodecRead.read", parse.BodyCompound, 0},     // repeats the action
		{"lib.FrameBinary.read", parse.BodyCompound, 0},   // different order
		{"lib.Frame.Codec.read", parse.BodyCompound, 0},   // different scopes
		{"lib.FrameCodec.tryRead", parse.BodyCompound, 0}, // partial action
		{"lib.FrameCodec.read", parse.BodySimple, 0},      // could forward to another implementation
		{"lib.FrameCodec.read", parse.BodyUnknown, 0},     // could be an interface
	} {
		h := &conceptHit{result: SearchResult{Name: tc.qualified[lastDot(tc.qualified)+1:], QualifiedName: tc.qualified, Kind: "method", form: tc.form}}
		if got := lex.describe(h).ownerSupport; got != tc.want {
			t.Errorf("%s (form %d): got %d, want %d", tc.qualified, tc.form, got, tc.want)
		}
	}
}

func TestBehaviorMultipleFormsOfAnAction(t *testing.T) {
	lex := newConceptRanker(conceptQuery{words: []string{"frames", "frame", "writes", "written"}, explain: true}, nil)
	for _, tc := range []struct {
		name     string
		matches  topicWords
		complete bool
	}{
		{"frame", 3, true},
		{"frameSize", 3, false},
		{"write", 12, true},
		{"write_frame", 15, true},
		{"writeFrameLimit", 15, false},
	} {
		got, all := lex.coverage(searchWords(tc.name, 24))
		if got != tc.matches || all != tc.complete {
			t.Errorf("%s matched %b (complete %v), want %b (complete %v)", tc.name, got, all, tc.matches, tc.complete)
		}
	}
}
