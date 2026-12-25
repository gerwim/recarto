package graph

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/parse"
)

func TestQuestionsShowImplementationForDocumentedOverload(t *testing.T) {
	const code = `// Calculates shipping price from weight and distance.
export function shippingPrice(weight: number, distance: number): number;
export function shippingPrice(a: number, b: number) {
  return a * b
}
`
	e, wt := indexedWorktree(t, map[string][]byte{"cost.ts": []byte(code)})
	for _, mode := range []string{"0", "fast", "1"} {
		t.Setenv("RECARTO_SEMANTIC", mode)
		for _, query := range []string{
			"How does shipping price use weight and distance?",
			"What happens to the shipping price when the distance and weight both double?",
		} {
			rs, err := e.Search(t.Context(), wt, query, "", "", 5)
			if err != nil || len(rs) != 1 || rs[0].Line != 3 {
				t.Fatalf("mode %s: got %+v, %v", mode, rs, err)
			}
			defs, _, err := e.ReadEvidence(t.Context(), wt, rs, MaxEvidenceBytes)
			if err != nil || !strings.Contains(defs[rs[0].Ref()].Text, "return a * b") {
				t.Fatalf("mode %s: missing body: %v, %v", mode, defs, err)
			}
		}
	}
	// Exact navigation must still expose the separate overloads.
	all, err := e.TaskSymbols(t.Context(), wt, TaskHints{Names: []string{"shippingPrice"}}, 4)
	if err != nil || len(all) != 2 {
		t.Fatalf("exact symbols: %+v, %v", all, err)
	}
}

func TestDocumentedOverloadSignatureFoldsThroughForwardingFacadeOntoWorker(t *testing.T) {
	const code = `/**
 * Shortens input text to at most n characters and appends an ellipsis suffix.
 */
export function truncate(data: string, n: number): string;
export function truncate(n: number): (data: string) => string;
export function truncate(...args: readonly unknown[]): unknown {
  return args.length === 1 ? (data: string) => truncateImplementation(data, args[0] as number) : truncateImplementation(args[0] as string, args[1] as number);
}

function truncateImplementation(data: string, n: number): string {
  const ellipsis = "...";
  if (data.length <= n) {
    return data;
  }
  if (n <= ellipsis.length) {
    return ellipsis.slice(0, n);
  }
  return data.slice(0, n - ellipsis.length) + ellipsis;
}
`
	e, wt := indexedWorktree(t, map[string][]byte{"truncate.ts": []byte(code)})
	t.Setenv("RECARTO_SEMANTIC", "0")
	rs, err := e.Search(t.Context(), wt, "Why does shortening text to a limit smaller than the ellipsis suffix return a slice of the suffix?", "", "", 5)
	if err != nil || len(rs) == 0 || rs[0].Name != "truncateImplementation" {
		t.Fatalf("expected documented overload signature to fold through 1-statement facade onto truncateImplementation, got %+v, %v", rs, err)
	}
	for _, q := range []string{
		"Where is truncate defined?",
		"Where is `truncate` defined for shortening text with an ellipsis suffix?",
	} {
		named, err := e.Search(t.Context(), wt, q, "", "", 5)
		if err != nil || len(named) == 0 || named[0].Name != "truncate" {
			t.Fatalf("%q: explicitly named symbol should preserve truncate, got %+v, %v", q, named, err)
		}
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

func TestLocalBodiesRequireASingleCompatibleDefinition(t *testing.T) {
	r := SearchResult{NodeID: "signature", Path: "lib", Name: "emit", QualifiedName: "Queue.emit", Kind: "method", Language: "ts", Score: 9}
	b := r
	b.NodeID, b.Score, b.form, b.Line = "implementation", 2, parse.BodyCompound, 12
	for _, tc := range []struct {
		name   string
		change func(*SearchResult)
		want   bool
	}{
		{"same operation", func(*SearchResult) {}, true},
		{"other file", func(x *SearchResult) { x.Path = "elsewhere" }, false},
		{"other owner", func(x *SearchResult) { x.QualifiedName = "Writer.emit" }, false},
		{"changed file", func(x *SearchResult) { x.fileHash = "different" }, false},
		{"other kind", func(x *SearchResult) { x.Kind = "function" }, false},
		{"other language", func(x *SearchResult) { x.Language = "go" }, false},
		{"test", func(x *SearchResult) { x.isTest = true }, false},
		{"another declaration", func(x *SearchResult) { x.form = parse.BodyUnknown }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := b
			tc.change(&h)
			in := []conceptHit{{result: r}, {result: h}}
			out := []SearchResult{r}
			preferLocalBodies(in, out)
			want := r
			if tc.want {
				want = b
				want.Score = r.Score
			}
			if out[0] != want || in[1].result.Score != b.Score {
				t.Fatalf("got %+v, candidate %+v", out, in[1])
			}
		})
	}
	other := b
	other.NodeID = "other"
	out := []SearchResult{r}
	preferLocalBodies([]conceptHit{{result: r}, {result: b}, {result: other}}, out)
	if out[0] != r {
		t.Fatalf("selected ambiguous overload: %+v", out)
	}
	explicit := r
	explicit.origin = explicitMatch
	out = []SearchResult{explicit}
	preferLocalBodies([]conceptHit{{result: r}, {result: b}}, out)
	if out[0] != explicit {
		t.Fatalf("substituted an explicit match: %+v", out)
	}
}
