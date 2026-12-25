package graph

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const bodyQuestion = "How does the canvas rotate pixels?"

func TestQuestionFindsVerifiedImplementationWithoutNameMatch(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	for file, src := range map[string]string{
		"main.rs": `fn execute() { let pixels = load(); canvas.rotate(pixels); }`,
		"main.go": `package p
func execute(){ pixels := load(); canvas.Rotate(pixels) }`,
		"main.ts": `export function execute() { const pixels = load(); canvas.rotate(pixels); }`,
		"main.py": "def execute():\n    pixels = load()\n    canvas.rotate(pixels)\n",
	} {
		t.Run(file, func(t *testing.T) {
			ctx := t.Context()
			e, wt := indexedWorktree(t, map[string][]byte{file: []byte(src),
				"tests/main.py": []byte("def run():\n    canvas.rotate(pixels)\n"),
				"split.py":      []byte("def a():\n    load(pixels)\ndef b():\n    canvas.rotate(data)\n"),
			})
			got, err := e.Search(ctx, wt, bodyQuestion, "", "", 5)
			if err != nil || len(got) != 1 || got[0].Name != "execute" || got[0].Path != file || !got[0].BehaviorMatch() {
				t.Fatalf("unanchored question: %+v %v", got, err)
			}
			source, _, err := e.ReadEvidence(ctx, wt, got, MaxEvidenceBytes)
			if err != nil || source[got[0].Ref()].Text == "" {
				t.Fatalf("unreadable result: %v %v", source, err)
			}
			for _, q := range []string{"canvas rotate pixels", "Where is canvas defined?", "Which tests cover canvas rotation of pixels?"} {
				got, err := e.Search(ctx, wt, q, "", "", 5)
				if err != nil {
					t.Fatal(err)
				}
				for _, h := range got {
					if h.Name == "execute" {
						t.Errorf("expanded %q into an unrelated declaration: %+v", q, h)
					}
				}
			}
			if got, err := e.SearchInFiles(ctx, wt, bodyQuestion, []string{"split.py"}, 5); err != nil || len(got) != 0 {
				t.Fatalf("widened explicit file: %v %v", got, err)
			}
		})
	}
}

func TestSourceRankingChecksVisibilityHashAndScope(t *testing.T) {
	const name = "main.go"
	const src = "package p\nfunc Main(){canvas.rotate(pixels)}"
	ctx := t.Context()
	e, wt := indexedWorktree(t, map[string][]byte{name: []byte(src)})
	other := t.TempDir()
	writeFile(t, other, name, src)
	if err := e.IndexFile(ctx, other, name, []byte(src), 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	gitInit(t, wt)
	ranking := newConceptRanker(parseConcept(bodyQuestion), nil).sourceRanking(combineRankings, false)
	check := func(root, lang string, want int) {
		t.Helper()
		got, err := e.sourceHits(ctx, &sourceCheckout{worktree: root}, lang, ranking)
		if err != nil || len(got) != want {
			t.Fatalf("worktree %s, language %q: %d hits %v", root, lang, len(got), err)
		}
	}
	check(wt, "go", 1)
	check(wt, "rust", 0)
	writeFile(t, wt, ".gitignore", name+"\n")
	check(wt, "", 0)
	writeFile(t, wt, ".gitignore", "")
	writeFile(t, wt, name, src+" ")
	check(wt, "", 0)
	check(other, "go", 1)
	if err := os.Remove(filepath.Join(wt, name)); err != nil {
		t.Fatal(err)
	}
	check(wt, "", 0)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.sourceHits(canceled, &sourceCheckout{worktree: wt}, "", ranking); !errors.Is(err, context.Canceled) {
		t.Fatalf("lost cancellation: %v", err)
	}
}

func TestSourcePostingLimitPreservesSelectiveIntersections(t *testing.T) {
	ctx := t.Context()
	e := newTestEngine(t)
	wt := t.TempDir()
	// Fill the head of the common word's posting list before the real
	// file. The answer must be independent of insertion order.
	_, err := e.st.DB.Exec(`WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
 INSERT INTO source_fts(rowid,tags) SELECT i,? FROM seq`, maxTermFiles+1, sourceTags("x.go", []byte("pixels")))
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.st.DB.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,source_rowid)
 SELECT 'id'||rowid,?,'x'||rowid||'.go','go','x',1,1,1,rowid FROM source_fts`, wt)
	if err != nil {
		t.Fatal(err)
	}
	const src = "package p\nfunc Main(){canvas.rotate(pixels)}"
	if err := e.IndexFile(ctx, wt, "main.go", []byte(src), 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	q := conceptQuery{words: []string{"pixels", "canvas", "rotate"}}
	for _, which := range []string{wt, t.TempDir()} {
		if _, err := e.st.DB.Exec(`UPDATE files SET worktree=? WHERE id LIKE 'id%'`, which); err != nil {
			t.Fatal(err)
		}
		got, err := q.sourceTerms(ctx, e.st.DB, wt, "")
		if err != nil || len(got.matched) != 1 {
			t.Fatalf("selective files: %v, %d", err, len(got.matched))
		}
		for _, mask := range got.matched {
			if mask != 7 {
				t.Fatalf("lost common term: %b", mask)
			}
		}
		if which == wt && got.weights[0] != 0 || which != wt && got.weights[0] == 0 {
			t.Errorf("wrong scope for document frequency: %v", got.weights)
		}
	}
}

func TestSourceRankFusionAgreesOnlyOnSameDefinition(t *testing.T) {
	hit := func(id, version string) conceptHit {
		return conceptHit{result: SearchResult{NodeID: id, Path: "model.rs", Name: "apply", QualifiedName: "Rule.apply", Kind: "method", fileHash: version}}
	}
	for _, row := range []struct {
		id, version string
		agree       bool
	}{
		{"a", "v1", true}, {"a", "v2", false}, {"b", "v1", false},
	} {
		a := hit("a", "v1")
		second := hit(row.id, row.version)
		ranked := fuseSources([]*conceptHit{&a}, []conceptHit{second}, sourceFusion{offset: 2, weight: .8})
		if len(ranked) != 1 || ranked[0] != &a || (a.result.Score > .5) != row.agree {
			t.Errorf("%+v => %v", row, ranked)
		}
	}
}

func TestProductNameDoesNotForceUnrelatedConstant(t *testing.T) {
	const question = "Where does MeshKit prepare incoming packages?"
	const keyword = "MeshKit"
	for _, row := range []struct {
		q     string
		topic bool
	}{
		{question, true}, {"Where is MeshKit defined?", false}, {"Who calls MeshKit?", false},
		{"How does `MeshKit` prepare incoming packages?", false},
		{"How does MeshKit() prepare incoming packages?", false},
		{"How does Pack.MeshKit prepare incoming packages?", false},
		{"How does MeshKit prepare incoming packages in main.go?", false},
	} {
		hints := ParseTask(row.q)
		if hints.topicName != row.topic {
			t.Errorf("%q: %+v", row.q, hints)
		}
	}
	h := ParseTask(question)
	hits := h.anchors([]SearchResult{{Name: keyword, Kind: "constant"}, {Name: keyword, Kind: "function"}})
	if len(hits) != 1 || hits[0].Kind != "function" {
		t.Fatalf("anchors: %+v", hits)
	}

	// An unquoted class mention in a process question must collapse owned
	// constructors under the class before filtering topic anchors, rather
	// than stranding constructors as false explicit subjects.
	e, wt := indexedWorktree(t, map[string][]byte{
		"DbString.cs": []byte(
			"namespace App {\n" +
				"  public class DbString {\n" +
				"    public const int DefaultLength = 4000;\n" +
				"    public DbString() {}\n" +
				"    public void AddParameter(int size) { if (size <= DefaultLength) {} }\n" +
				"  }\n" +
				"}\n"),
	})
	clues := ParseTask("With Length set to -1 on a variable length DbString, what parameter sizes are used?")
	if !clues.topicName {
		t.Fatalf("expected topicName for unquoted DbString, got %+v", clues)
	}
	decls, err := e.TaskSymbols(t.Context(), wt, clues, 5)
	if err != nil || len(decls) != 0 {
		t.Fatalf("owned constructor survived topic filtering: %+v %v", decls, err)
	}
}

func TestSourceRankingDoesNotChangeAPIQuestions(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	e, wt := indexedWorktree(t, map[string][]byte{
		"worker.py": []byte("def execute():\n    canvas.rotate(pixels)\n"),
	})
	for _, text := range []string{"How do I rotate canvas pixels?", "Which API rotates canvas pixels?", "Where do we rotate canvas pixels?"} {
		hits, err := e.Search(t.Context(), wt, text, "", "", 5)
		if err != nil || len(hits) != 0 {
			t.Errorf("%q expanded to implementation details: %v, %v", text, hits, err)
		}
	}
}

func TestLeadingDocumentationCanExplainAnOpaqueName(t *testing.T) {
	q := conceptQuery{explain: true, words: []string{"slicing", "handles", "repeated", "ranges"}}
	const repeated, ranges topicWords = 1 << 2, 1 << 3
	h := &conceptHit{behavior: &behaviorEvidence{doc: repeated | ranges}}
	if q.sourcePolicy([]*conceptHit{h}) != additionalLocation {
		t.Error("discarded API documentation")
	}
	h.behavior.name = repeated
	if q.sourcePolicy([]*conceptHit{h}) != combineRankings {
		t.Error("counted an API name as independent documentation")
	}
}

func TestImplementationQuestionRequiresDeclarationEvidence(t *testing.T) {
	for _, text := range []string{"What writes the canvas pixels?", "Where are canvas pixels written?", "When are canvas pixels flushed?", "Why are canvas pixels blank?"} {
		q := parseConcept(text)
		if q.sourcePolicy(nil) != declarationsOnly || q.sourcePolicy([]*conceptHit{{}}) != additionalLocation {
			t.Errorf("%q must only extend existing results", text)
		}
	}
	for _, text := range []string{"Which API writes canvas pixels?", "How can I write canvas pixels?", "Where is Paint defined?", "Where are canvas pixels written in main.rs?", "Why are canvas pixels blank in main.rs?"} {
		q := parseConcept(text)
		if q.sourcePolicy([]*conceptHit{{}}) != declarationsOnly {
			t.Errorf("%q should keep the declared scope", text)
		}
	}
}

func TestSupplementOnlyPromotesOneVerifiedDefinition(t *testing.T) {
	makeHit := func(name, id string) conceptHit {
		return conceptHit{result: SearchResult{NodeID: id, Path: "parser.rs", Name: name, fileHash: "v1"}, behavior: &behaviorEvidence{name: 1}}
	}
	for _, existing := range []bool{false, true} {
		var ranked []*conceptHit
		for _, name := range []string{"a", "b", "c", "d", "e", "f"} {
			h := makeHit(name, name)
			ranked = append(ranked, &h)
		}
		// The graph hit carries the links and documentation. A namesake,
		// stale copy or body without a name match must not borrow its rank.
		target := makeHit("g", "g")
		if existing {
			target = *ranked[5]
			ranked[5].documentation = "retain"
		}
		source := []conceptHit{makeHit("a", "a"), makeHit("e", "other"), makeHit("e", "e"), makeHit("noise", "noise"), target, makeHit("second", "second")}
		source[2].result.fileHash = "v0"
		source[3].behavior.name = 0
		got := supplementSources(ranked, source)
		want := 7
		if existing {
			want = 6
		}
		if len(got) != want || got[4].result.NodeID != target.result.NodeID || got[5].result.Name != "e" || existing && got[4].documentation != "retain" {
			t.Fatalf("existing %t: %+v", existing, got)
		}
		for i, name := range []string{"a", "b", "c", "d"} {
			if got[i].result.Name != name {
				t.Errorf("changed result %d", i+1)
			}
		}
	}
}

func TestCausalQuestionFindsBodyBeyondNamedDeclaration(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "1")
	const task = "Why does the image cache drop expired frames?"
	for path, src := range map[string]string{
		"cache.go": "package p\nfunc ImageCache(){}\nfunc prune(){for _, frame:=range frames { if frame.Expired(){ imageCache.Drop(frame) } }}",
		"cache.rs": "fn image_cache() {}\nfn prune() { for frame in frames { if frame.expired() { image_cache.drop(frame); } } }",
	} {
		t.Run(path, func(t *testing.T) {
			e, wt := indexedWorktree(t, map[string][]byte{path: []byte(src)})
			hits, err := e.Search(t.Context(), wt, task, "", "", 5)
			if err != nil || len(hits) < 2 || hits[1].Name != "prune" {
				t.Fatalf("missing implementation: %v, %v", qualNames(hits), err)
			}
			scoped, err := e.SearchInFiles(t.Context(), wt, task, []string{"other.go"}, 5)
			if err != nil || len(scoped) != 0 {
				t.Fatalf("widened file scope: %v, %v", qualNames(scoped), err)
			}
			writeFile(t, wt, path, src+" ")
			hits, err = e.Search(t.Context(), wt, task, "", "", 5)
			if err != nil || len(hits) != 1 || hits[0].Name == "prune" {
				t.Fatalf("used stale source: %v, %v", qualNames(hits), err)
			}
		})
	}
}

func TestSourceRankingRespectsDirection(t *testing.T) {
	for _, tc := range []struct{ question, body, reverse string }{
		{"How does a job transition from READY to ACTIVE?", "job.transition(READY, active)", "job.transition(ACTIVE, ready)"},
		{"How do records map from legacy to current?", "records = {legacy: current}", "records = {current: legacy}"},
		{"Where is an event routed from primary to backup?", "event = {primary => backup}", "event = {backup => primary}"},
	} {
		q := parseConcept(tc.question)
		r := newConceptRanker(q, nil).sourceRanking(combineRankings, true)
		score := func(body string) float64 {
			h := conceptHit{result: SearchResult{Name: "dispatch"}}
			if !r.score(&h, []byte(body), 1).direct {
				t.Fatalf("missing direct match for %q with %q", body, q.words)
			}
			return h.result.Score
		}
		if got, opposite := score(tc.body), score(tc.reverse); got <= opposite {
			t.Errorf("%s: forward %v should beat reverse %v", tc.question, got, opposite)
		}
	}
}

func TestSourceDirectionNeedsBothWholeTerms(t *testing.T) {
	q := parseConcept("How does a job transition from READY to ACTIVE?")
	m := q.mapping()
	if m == nil || !m.MatchString("route(job,READY, ACTIVE)") {
		t.Fatal("lost direct mapping")
	}
	for _, s := range []string{"READY, reactivated", "already, ACTIVE", "active: ready", "ready,\nactive", "ready_to_active", "ready, initial, active"} {
		if m.MatchString(s) {
			t.Errorf("credited %q", s)
		}
	}
	q.files = []string{"jobs.go"}
	if q.mapping() != nil {
		t.Error("named path is scoped")
	}
	for _, s := range []string{"How does a job move to ACTIVE from READY?", "How does a job move from active to active?", "Which tests cover transitions from READY to ACTIVE?"} {
		if parseConcept(s).mapping() != nil {
			t.Errorf("unexpected preference for %q", s)
		}
	}
}

func TestSourceRankingPrefersAnIntactDiagnostic(t *testing.T) {
	for _, tc := range []struct{ question, body, scattered string }{
		{"How does a job retry if the lease is no longer valid?", "retry(job, f'{lease} is no longer valid')", "retry(job, f'{lease} is valid no longer')"},
		{"Why does the worker wait when a device is in use?", "worker.wait('Device is in use')", "worker.wait('Use is in device')"},
		{"How does the listener detect that a request is too large?", "listener.error('request is too large')", "listener.error('too large is request')"},
	} {
		q := parseConcept(tc.question)
		r := newConceptRanker(q, nil).sourceRanking(combineRankings, true)
		score := func(body string) float64 {
			h := conceptHit{result: SearchResult{Name: "check"}}
			if !r.score(&h, []byte(body), 1).direct {
				t.Fatalf("no direct match for %q with %q", body, q.words)
			}
			return h.result.Score
		}
		if got, other := score(tc.body), score(tc.scattered); got <= other {
			t.Errorf("%s: phrase %v should beat scattered %v", tc.question, got, other)
		}
	}
}
