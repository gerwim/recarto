package graph

import (
	"context"
	"strings"
	"testing"
)

// indexInto does not run cross-file resolve, so the call edge below stays
// unresolved (dst_node_id NULL, dst_name "Target") — exactly the case the
// dst_name fallback must still find, mirroring Implementations.
func TestReferencesFindsUnresolvedCallEdgesByName(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "a.go", "package p\nfunc Target() {}\n")
	indexInto(t, e, wt, "b.go", "package p\nfunc Caller() { Target() }\n")

	refs, meta, err := e.References(ctx, wt, "Target", 0)
	if err != nil {
		t.Fatal(err)
	}
	if !meta.Resolved {
		t.Error("Resolved = false, want true (Target is an indexed node)")
	}
	var edgeHit bool
	for _, r := range refs {
		if r.Path == "b.go" && r.Line == 2 && r.Kind == "calls" {
			edgeHit = true
			if r.From != "Caller" {
				t.Errorf("From = %q, want Caller", r.From)
			}
		}
	}
	if !edgeHit {
		t.Fatalf("no calls-edge reference at b.go:2 in %+v", refs)
	}
}

func TestReferencesTextFallbackAndDedup(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "a.go", "package p\nfunc Target() {}\n")
	indexInto(t, e, wt, "b.go", "package p\nfunc Caller() { Target() }\n")
	writeFile(t, wt, "README.md", "Target is documented here. TargetFactory is not it.\n")

	refs, _, err := e.References(ctx, wt, "Target", 0)
	if err != nil {
		t.Fatal(err)
	}
	var textHit bool
	siteCount := 0
	for _, r := range refs {
		if r.Path == "README.md" && r.Kind == "text" {
			textHit = true
		}
		if r.Path == "b.go" && r.Line == 2 {
			siteCount++ // the calls edge must suppress the duplicate text match
		}
	}
	if !textHit {
		t.Errorf("no text reference from README.md in %+v", refs)
	}
	if siteCount != 1 {
		t.Errorf("b.go:2 appears %d times, want 1 (edge hit dedupes the text match)", siteCount)
	}
}

func TestTextReferencesAreTextOnlyWithoutGraphSymbols(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "a.go", "package p\nfunc Target() { /* Target */ }\n")
	writeFile(t, wt, "README.md", "Target is documented.\n")
	refs, meta, err := e.TextReferences(ctx, wt, " Target ", 10, true)
	if err != nil {
		t.Fatal(err)
	}
	if meta.Resolved || len(refs) == 0 {
		t.Fatalf("text refs meta/results = %+v, %+v", meta, refs)
	}
	for _, ref := range refs {
		if ref.Kind != "text" || ref.From != "" {
			t.Errorf("text-only reference carries graph data: %+v", ref)
		}
	}
	if got := ReferenceName("  Body::Run  "); got != "Body.Run" {
		t.Errorf("ReferenceName = %q, want Body.Run", got)
	}
}

func TestReferencesFlagsTestFiles(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "a.go", "package p\nfunc Target() {}\n")
	indexInto(t, e, wt, "a_test.go", "package p\nfunc helper() { Target() }\n")

	refs, _, err := e.References(ctx, wt, "Target", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		if r.Path == "a_test.go" && !r.IsTest {
			t.Errorf("reference in a_test.go not flagged IsTest: %+v", r)
		}
	}
}

// TestReferencesDottedInputNarrowsReceiver checks that dotted input (e.g.
// "Cache.Get") constrains the dst_name arm to matching receiver so that
// unrelated same-named calls (x.Get() on an unrelated receiver) are NOT
// returned as edge hits, while a proper Cache.Get() call IS returned.
func TestReferencesDottedInputNarrowsReceiver(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()

	// a.go: defines Cache and its Get method
	indexInto(t, e, wt, "a.go", "package p\ntype Cache struct{}\nfunc (c Cache) Get() {}\n")
	// b.go: calls Cache.Get() — matches Cache receiver
	indexInto(t, e, wt, "b.go", "package p\nfunc caller() { Cache.Get() }\n")
	// c.go: calls x.Get() on an unrelated receiver
	indexInto(t, e, wt, "c.go", "package p\nfunc other() { x.Get() }\n")

	refs, _, err := e.References(ctx, wt, "Cache.Get", 0)
	if err != nil {
		t.Fatal(err)
	}

	for _, r := range refs {
		if r.Kind == "calls" && r.Path == "c.go" {
			t.Errorf("edge hit from c.go included — unrelated receiver should be filtered: %+v", r)
		}
	}
	var bHit bool
	for _, r := range refs {
		if r.Kind == "calls" && r.Path == "b.go" {
			bHit = true
		}
	}
	if !bHit {
		t.Errorf("no calls-edge hit at b.go; refs = %+v", refs)
	}
}

// TestReferencesTruncatedHonestAtExactLimit pins the reviewer's scenario:
// edge hits == limit but an unseen text ref exists → Truncated must be true.
func TestReferencesTruncatedHonestAtExactLimit(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()

	// Two callers → 2 edge refs
	indexInto(t, e, wt, "a.go", "package p\nfunc Target() {}\n")
	indexInto(t, e, wt, "b.go", "package p\nfunc Caller1() { Target() }\n")
	indexInto(t, e, wt, "c.go", "package p\nfunc Caller2() { Target() }\n")
	// README has a text ref that the edge query won't find
	writeFile(t, wt, "README.md", "Target is also mentioned here.\n")

	refs, meta, err := e.References(ctx, wt, "Target", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(refs) != 2 {
		t.Errorf("len(refs) = %d, want 2", len(refs))
	}
	if !meta.Truncated {
		t.Errorf("Truncated = false, want true (unseen text ref exists beyond the limit)")
	}
}

// TestReferencesWordBoundaryPrecision asserts that TargetFactory on its own
// line does NOT produce a text reference (the word-boundary regex must not
// match TargetFactory when searching for Target).
func TestReferencesWordBoundaryPrecision(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "a.go", "package p\nfunc Target() {}\n")
	// README has Target on one line and TargetFactory on a separate line
	writeFile(t, wt, "README.md", "Target is documented here.\nTargetFactory is not it.\n")

	refs, _, err := e.References(ctx, wt, "Target", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		if r.Path == "README.md" && r.Kind == "text" && r.Line == 2 {
			t.Errorf("text hit at README.md:2 (TargetFactory line) — word-boundary regex must not match: %+v", r)
		}
	}
}

func TestReferencesCountEveryLineUpToLimit(t *testing.T) {
	e, wt, ctx := newTestEngine(t), t.TempDir(), context.Background()
	writeFile(t, wt, "notes.md", strings.Repeat("use Réviser and Target\n", 17)+"RéviserPlus\n")
	for _, limit := range []int{9, 10, 16, 17, 50} {
		got, meta, err := e.References(ctx, wt, "Target", limit)
		if err != nil || len(got) != min(17, limit) || meta.Truncated != (limit < 17) {
			t.Errorf("limit=%d: %d refs %+v %v", limit, len(got), meta, err)
		}
		got, meta, err = e.TextReferences(ctx, wt, "Réviser", limit, true)
		if err != nil || len(got) != min(17, limit) || meta.Truncated != (limit < 17) {
			t.Errorf("text limit=%d: %d refs %+v %v", limit, len(got), meta, err)
		}
	}
}

func TestReferencesExcludeDeclarationsAndOtherTargets(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"api.go": []byte(`package api
type Cache struct{}
func (c Cache) Open() {}
type File struct{}
func (f File) Open() {}
func read(f File) { f.Open() }
func run(c Cache) { c.Open() }
`),
	})
	refs, meta, err := e.References(t.Context(), wt, "Cache.Open", 1)
	if err != nil || !meta.Resolved || meta.Truncated || len(refs) != 1 || refs[0].From != "run" || refs[0].Match != "resolved" {
		t.Errorf("only one use of Cache.Open: %+v %+v %v", refs, meta, err)
	}
	refs, meta, err = e.References(t.Context(), wt, "Open", 2)
	if err != nil || !meta.Resolved || meta.Truncated || len(refs) != 2 || refs[0].From != "read" || refs[1].From != "run" {
		t.Errorf("both uses of Open: %+v %+v %v", refs, meta, err)
	}
}

func TestReferencesKeepRealUsesOnDeclarationLines(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"api.go": []byte(`package api
func Loop(n int) { if n > 0 { Loop(n-1) } }
func Mention() {} // Mention is used by a plugin.
func Absent() {}
`),
	})
	for _, tc := range []struct {
		name, kind string
		line       int
	}{
		{"Loop", "calls", 2},
		{"Mention", "text", 3},
		{"Absent", "", 0},
	} {
		refs, meta, err := e.References(t.Context(), wt, tc.name, 1)
		want := 1
		if tc.line == 0 {
			want = 0
		}
		if err != nil || !meta.Resolved || meta.Truncated || len(refs) != want || (want > 0 && (refs[0].Kind != tc.kind || refs[0].Line != tc.line)) {
			t.Errorf("%s: %+v %+v %v", tc.name, refs, meta, err)
		}
	}
	// The definition moved away. An indexed location must never suppress
	// a live mention in the replacement file.
	writeFile(t, wt, "api.go", "package api\n\n\n// Absent is now part of the driver.\n")
	refs, meta, err := e.References(t.Context(), wt, "Absent", 1)
	if err != nil || meta.Truncated || len(refs) != 1 || refs[0].Kind != "text" || refs[0].From != "" || refs[0].Line != 4 {
		t.Errorf("live mention: %+v %+v %v", refs, meta, err)
	}
}

func TestReferencesPagePastDeclarations(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"a.go": []byte("package a\ntype A struct{}\nfunc (A) Get(){}\ntype B struct{}\nfunc (B) Get(){}\n"),
	})
	writeFile(t, wt, "z.md", "Get is called from a plugin\n")
	check := func(refs []Reference, meta ReferencesMeta, err error) {
		t.Helper()
		if err != nil || meta.Truncated || len(refs) != 1 || refs[0].Kind != "text" || refs[0].Path != "z.md" {
			t.Errorf("want only documentation: %+v %+v %v", refs, meta, err)
		}
	}
	check(e.References(t.Context(), wt, "Get", 1))
	check(e.TextReferences(t.Context(), wt, "Get", 1, false))
}

func TestReferenceWordBoundaries(t *testing.T) {
	const text = "éUse Use界 Use\u0301 ²Use Use_ _Use é$ Use.Use!"
	first := strings.Index(text, "Use.Use")
	for skip, want := range []int{first, first + 4, -1} {
		start, end, ok := wordIndex([]byte(text), []byte("Use"), skip)
		if ok != (want >= 0) || (ok && (start != want || end != want+3)) {
			t.Errorf("skip=%d got %d-%d %v, want %d", skip, start, end, ok, want)
		}
	}
}

func TestReferencesPreferResolvedUses(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"z.go": []byte("package api\nfunc Target(){}\nfunc Caller(){ Target() }\n"),
	})
	indexInto(t, e, wt, "a.go", "package api\nfunc Unknown(){ Target() }\n")
	refs, meta, err := e.References(t.Context(), wt, "Target", 1)
	if err != nil || !meta.Truncated || len(refs) != 1 || refs[0].From != "Caller" || refs[0].Match != "resolved" {
		t.Errorf("first result: %+v %+v %v", refs, meta, err)
	}
}

func TestMultilineCallIsNotRepeatedAsText(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{"runner.go": []byte(`package main
type Client struct{}
func (c Client) Flush() {}
func Run(c Client) {
    c.
        Flush()
}
`)})
	got, meta, err := e.References(t.Context(), wt, "Client.Flush", 10)
	if err != nil || len(got) != 1 || got[0].Kind != "calls" || got[0].Line != 6 || got[0].From != "Run" || !meta.Resolved {
		t.Fatalf("multiline use: %+v %+v %v", got, meta, err)
	}
}
