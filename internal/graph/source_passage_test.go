package graph

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/embedding/minilm"
)

func TestLocationQuestionsUseVerifiedOperations(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	const task = "Where are settings filtered by prefix before being exposed to the client?"
	for path, src := range map[string]string{
		"src/main.go": "package p\nfunc collect(){for key,value:= range settings { if strings.HasPrefix(key, prefix){clientValues[key]=value} }}",
		"src/main.py": "def collect():\n    for key, value in settings.items():\n        if key.startswith(prefix):\n            client_values[key] = value\n",
		"src/main.ts": "function collect(){ for(const key of Object.keys(settings)){ if(key.startsWith(prefix)){clientValues[key]=settings[key]} } }",
		"src/main.rs": "fn collect(){ for (key,value) in settings { if key.starts_with(prefix) {client_values.insert(key,value);} }}",
	} {
		t.Run(path, func(t *testing.T) {
			e, wt := indexedWorktree(t, map[string][]byte{path: []byte(src)})
			ctx := t.Context()
			got, err := e.Search(ctx, wt, task, "", "", 5)
			if err != nil || len(got) != 1 || got[0].Name != "collect" || got[0].Path != path {
				t.Fatalf("body-only location: %v, %v", qualNames(got), err)
			}
			for _, query := range []string{
				"Where are settings for the international airline ticket calendar filtered?",
				"Which tests cover filtering settings by prefix for the client?",
				"How can I filter settings for the client by prefix?",
			} {
				got, err := e.Search(ctx, wt, query, "", "", 5)
				if err != nil || len(got) != 0 {
					t.Errorf("%q leaked %v, %v", query, qualNames(got), err)
				}
			}
			writeFile(t, wt, path, src+" ")
			got, err = e.Search(ctx, wt, task, "", "", 5)
			if err != nil || len(got) != 0 {
				t.Errorf("used stale bytes: %v, %v", qualNames(got), err)
			}
		})
	}
}

func TestPassageWindowOwnsBoundedSource(t *testing.T) {
	var window passageWindow
	file := []byte("function first")
	for i := range 2 * maxPassages {
		name := fmt.Sprintf("op%02d", i)
		copy(file[9:], name)
		h := conceptHit{result: SearchResult{Name: name, Score: float64(i)}, start: 9, end: 13}
		window.consider(h, file, 1, sourceMatch{words: 3})
	}
	clear(file)
	if len(window.top) != maxPassages {
		t.Fatalf("window grew to %d", len(window.top))
	}
	for i, p := range window.top {
		want := fmt.Sprintf("op%02d", 2*maxPassages-1-i)
		if p.body != want || p.hit.result.Name != want {
			t.Errorf("rank %d: hit %q, code %q, want %q", i, p.hit.result.Name, p.body, want)
		}
	}
	r := newConceptRanker(parseConcept("Where does this operation handle incoming requests?"), embedding.Default())
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := window.rank(ctx, r, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled rank: %v", err)
	}
}

func TestPassageCachesOnlyDeclarationDescriptions(t *testing.T) {
	var cache descriptionCache
	r := newConceptRanker(parseConcept("Where does the editor store previews before publishing?"), embedding.Default())
	w := passageWindow{model: minilm.Default(), descriptions: &cache, unanchored: true, top: []passage{
		{body: "queue.WritePrivateDraft(previewID, contents)", hit: conceptHit{result: SearchResult{QualifiedName: "Editor.SavePreview"}, documentation: "store a draft until the editor is ready"}},
	}}
	p := &w.top[0]
	name := strings.Join(searchWords(p.hit.result.QualifiedName, 16), " ")
	prompt := strings.Join(r.query.words, " ")
	cached := func(s string) bool { return cache.lookup(sha256.Sum256([]byte(s))) != nil }
	for _, doc := range []string{p.hit.documentation, "queue the pending changes on disk"} {
		p.hit.documentation = doc
		if _, err := w.rank(t.Context(), r, nil); err != nil {
			t.Fatal(err)
		}
		if !cached(passageText(name, doc)) {
			t.Error("verified description not cached")
		}
		live := passageText(name, r.bestSegment(r.centroid(), p.body))
		if cached(prompt) || cached(live) {
			t.Fatal("cached question or live body")
		}
	}
}

func TestPassageWindowRequiresCorroboration(t *testing.T) {
	doc := func(mask topicWords, direct bool) passage {
		return passage{hit: conceptHit{result: SearchResult{Name: "check"}, behavior: &behaviorEvidence{}}, match: sourceMatch{words: mask, direct: direct}}
	}
	weak := doc(3, false)
	broad := doc(7, false)
	w := passageWindow{unanchored: true, top: []passage{weak, broad}}
	// Matching the same pair of words more than once cannot supply a
	// missing third term. Support must come from the same operation.
	v := [][]float32{{1}, {.46}, {.46}, {.12}, {.2}}
	if hits := w.selectHits(v, nil); len(hits) != 0 {
		t.Errorf("promoted unrelated inputs: %v", hits)
	}
	v[4][0] = .46
	if hits := w.selectHits(v, nil); len(hits) != 2 {
		t.Errorf("missed corroborated group: %v", hits)
	}
	w.unanchored = false
	w.top = []passage{doc(7, true)}
	prior := []conceptHit{{result: SearchResult{Name: "original"}}}
	if hits := w.selectHits(v[:3], prior); len(hits) != 1 || hits[0].result.Name != "original" {
		t.Error("a weak score displaced a verified answer")
	}
	// Eligible declaration agreement corroborates a borderline body match.
	corr := doc(7, false)
	corr.hit.result.NodeID = "lex1"
	w = passageWindow{unanchored: true, eligible: map[string]bool{"lex1": true}, top: []passage{corr}}
	if hits := w.selectHits([][]float32{{1}, {.28}, {.26}}, nil); len(hits) != 1 {
		t.Errorf("missed lexically corroborated body match: %v", hits)
	}
}

func TestPassagePlanKeepsSearchModesAndScopes(t *testing.T) {
	q := parseConcept("Where does the client filter settings by prefix?")
	for _, mode := range []semanticMode{wordSimilarity, lexicalOnly} {
		if plan := q.expansion(nil, mode); plan.passages || plan.documents || plan.policy != declarationsOnly {
			t.Fatalf("mode %d ran contextual expansion: %+v", mode, plan)
		}
	}
	if plan := q.expansion(nil, contextualSimilarity); !plan.passages || plan.policy != confirmedLocations {
		t.Fatalf("missed contextual fallback: %+v", plan)
	}
}

func BenchmarkPassageWindow(b *testing.B) {
	r := newConceptRanker(parseConcept("Where are settings filtered by prefix before being exposed to the client?"), embedding.Default())
	w := passageWindow{model: minilm.Default(), unanchored: true}
	for i := range maxPassages {
		name := fmt.Sprintf("config.filter%d", i)
		w.top = append(w.top, passage{body: "for key, value := range settings { if strings.HasPrefix(key,prefix) { clientValues[key] = value } }",
			hit: conceptHit{result: SearchResult{QualifiedName: name}}, match: sourceMatch{words: 7}})
	}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if _, err := w.rank(b.Context(), r, nil); err != nil {
			b.Fatal(err)
		}
	}
}
