package graph

import (
	"context"
	"strings"
	"testing"
)

func TestSnippetReturnsSymbolSource(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	content := "package p\n\nfunc Target() int {\n\treturn 42\n}\n\nfunc Other() {}\n"
	writeFile(t, wt, "t.go", content)
	src, _ := FSSource{Root: wt}.Read("t.go")
	if err := e.IndexFile(ctx, wt, "t.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	res, err := e.Snippet(ctx, wt, "t.go", "Target")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Snippet, "func Target() int") || !strings.Contains(res.Snippet, "return 42") {
		t.Errorf("snippet = %q, want the Target function body", res.Snippet)
	}
	if strings.Contains(res.Snippet, "func Other") {
		t.Errorf("snippet leaked Other; should be just Target")
	}
	saved, _ := e.led.Get(ctx, "lifetime", "graph_tokens_saved")
	if saved <= 0 {
		t.Errorf("graph_tokens_saved = %d, want > 0", saved)
	}
}

func TestSnippetByNameUniqueReturnsSource(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "a.go", "package p\n\nfunc Uniq() int {\n\treturn 7\n}\n")
	src, _ := FSSource{Root: wt}.Read("a.go")
	if err := e.IndexFile(ctx, wt, "a.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	res, cands, err := e.SnippetByName(ctx, wt, "Uniq")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || !strings.Contains(res.Snippet, "func Uniq() int") {
		t.Errorf("res = %+v, want the Uniq body", res)
	}
	if len(cands) != 0 {
		t.Errorf("candidates = %v, want none for a unique name", cands)
	}
}

func TestHasSymbolAndContentNoSymbols(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	code := "package p\nfunc Target() {\n // marker\n}\n"
	writeFile(t, wt, "a.go", code)
	src, _ := FSSource{Root: wt}.Read("a.go")
	if err := e.IndexFile(ctx, wt, "a.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, symbol string
		want         bool
	}{{"", "Target", true}, {"a.go", "Target", true}, {"other.go", "Target", false}, {"", "Missing", false}} {
		got, err := e.HasSymbol(ctx, wt, tc.path, tc.symbol)
		if err != nil || got != tc.want {
			t.Errorf("HasSymbol(%q, %q) = %v, %v; want %v", tc.path, tc.symbol, got, err, tc.want)
		}
	}
	withSymbol, _, err := e.SearchContentWithMeta(ctx, wt, "marker", ContentSearchOpts{Limit: 10})
	if err != nil || len(withSymbol) != 1 || withSymbol[0].Symbol != "Target" {
		t.Fatalf("content with symbols = %+v, %v", withSymbol, err)
	}
	withoutSymbol, _, err := e.SearchContentWithMeta(ctx, wt, "marker", ContentSearchOpts{Limit: 10, NoSymbols: true})
	if err != nil || len(withoutSymbol) != 1 || withoutSymbol[0].Symbol != "" || withoutSymbol[0].Kind != "" {
		t.Fatalf("content without symbols = %+v, %v", withoutSymbol, err)
	}
}

func TestSnippetByNameAmbiguousReturnsCandidates(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "a.go", "package a\n\nfunc Dup() {}\n")
	writeFile(t, wt, "b.go", "package b\n\nfunc Dup() {}\n")
	for _, f := range []string{"a.go", "b.go"} {
		src, _ := FSSource{Root: wt}.Read(f)
		if err := e.IndexFile(ctx, wt, f, src, 1, int64(len(src))); err != nil {
			t.Fatal(err)
		}
	}
	res, cands, err := e.SnippetByName(ctx, wt, "Dup")
	if err != nil {
		t.Fatal(err)
	}
	if res.Found {
		t.Errorf("ambiguous name should not resolve to a single snippet, got %+v", res)
	}
	if len(cands) != 2 {
		t.Fatalf("candidates = %d, want 2", len(cands))
	}
	for _, c := range cands {
		if c.Path == "" || c.StartLine == 0 {
			t.Errorf("candidate missing locator: %+v", c)
		}
	}
}

func TestSnippetByNameOverloadsReturnAllBodies(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	// Two overloads of Add share one qualified name (N.Calc.Add) — and one file.
	// Neither a qualified name nor a file path can disambiguate them, so the old
	// "ambiguous; re-run with a qualified name or the file" advice was unfollowable
	// and forced the agent to read the whole file. The overloads ARE the answer:
	// return every body in one result so the agent stays in recarto.
	code := "namespace N;\nclass Calc {\n" +
		"  public int Add(int a, int b) { return a + b; }\n" +
		"  public string Add(string a, string b) { return a + b; }\n}"
	writeFile(t, wt, "Calc.cs", code)
	src, _ := FSSource{Root: wt}.Read("Calc.cs")
	if err := e.IndexFile(ctx, wt, "Calc.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	res, cands, err := e.SnippetByName(ctx, wt, "Add")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found {
		t.Fatalf("overloaded Add should resolve to a combined snippet, got Found=false cands=%v", cands)
	}
	if len(cands) != 0 {
		t.Errorf("a resolved overload set must not also return candidates, got %v", cands)
	}
	if !strings.Contains(res.Snippet, "int Add(int a, int b)") || !strings.Contains(res.Snippet, "string Add(string a, string b)") {
		t.Errorf("combined snippet must contain BOTH overloads, got:\n%s", res.Snippet)
	}
	// Each body must be locatable: the per-overload location header carries file:line.
	if !strings.Contains(res.Snippet, "Calc.cs:3") || !strings.Contains(res.Snippet, "Calc.cs:4") {
		t.Errorf("combined snippet must label each overload with its file:line, got:\n%s", res.Snippet)
	}
}

// TestSnippetByNameDottedSuffixResolves proves snippet accepts a Type.Method
// suffix (e.g. "A.Run") the same way trace_call_path's nodesByName does. An LLM
// that found "DefaultRequestExecutor.EnrichContext" via `graph callees` and pastes
// that exact string into `graph snippet` must NOT get a false miss that forces a
// whole-file Read — the two commands must resolve the same identifier form.
func TestSnippetByNameDottedSuffixResolves(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	// Two classes share the bare name Run; only the Type.Method suffix disambiguates.
	writeFile(t, wt, "svc.cs",
		"namespace N;\n"+
			"public class A { public int Run() { return 1; } }\n"+
			"public class B { public int Run() { return 2; } }\n")
	src, _ := FSSource{Root: wt}.Read("svc.cs")
	if err := e.IndexFile(ctx, wt, "svc.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	// Bare name is ambiguous (two candidates) — unchanged behaviour.
	if _, cands, err := e.SnippetByName(ctx, wt, "Run"); err != nil || len(cands) < 2 {
		t.Fatalf("bare Run should stay ambiguous, got cands=%d err=%v", len(cands), err)
	}
	// "A.Run" — a Type.Method suffix of N.A.Run — must resolve to exactly one body.
	res, cands, err := e.SnippetByName(ctx, wt, "A.Run")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || len(cands) != 0 {
		t.Fatalf("A.Run (Type.Method suffix) should resolve uniquely, got res.Found=%v cands=%v", res.Found, cands)
	}
	if !strings.Contains(res.Snippet, "return 1") {
		t.Errorf("A.Run resolved to the wrong body: %q", res.Snippet)
	}
}

func TestSnippetByNameQualifiedDisambiguates(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	// Two methods share the bare name Run but differ by receiver/qualified name.
	writeFile(t, wt, "svc.go", "package p\n\ntype A struct{}\n\nfunc (A) Run() int {\n\treturn 1\n}\n\ntype B struct{}\n\nfunc (B) Run() int {\n\treturn 2\n}\n")
	src, _ := FSSource{Root: wt}.Read("svc.go")
	if err := e.IndexFile(ctx, wt, "svc.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	// Bare name is ambiguous.
	_, cands, err := e.SnippetByName(ctx, wt, "Run")
	if err != nil {
		t.Fatal(err)
	}
	if len(cands) < 2 {
		t.Fatalf("bare Run should be ambiguous, got %d candidates", len(cands))
	}
	// The qualified name picks exactly one.
	qn := cands[0].QualifiedName
	if qn == "" {
		t.Fatal("candidate has no qualified name to disambiguate with")
	}
	res, cands2, err := e.SnippetByName(ctx, wt, qn)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found || len(cands2) != 0 {
		t.Errorf("qualified %q should resolve uniquely, got res=%+v cands=%v", qn, res, cands2)
	}
}

// TestSnippetByNameTypePreferredOverOwnConstructor: in C#/Java a type and its
// constructor share the bare name, so a file-less snippet lookup for the type
// matched both and bounced the agent with a spurious "ambiguous" disambiguation.
// The constructor is owned by (nested in) the type, so it is not a real
// alternative — the lookup resolves directly to the type's source.
func TestSnippetByNameTypePreferredOverOwnConstructor(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "Widget.cs", "namespace App;\n\npublic class Widget\n{\n    public Widget() { }\n\n    public void Run() { }\n}\n")
	src, _ := FSSource{Root: wt}.Read("Widget.cs")
	if err := e.IndexFile(ctx, wt, "Widget.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	res, cands, err := e.SnippetByName(ctx, wt, "Widget")
	if err != nil {
		t.Fatal(err)
	}
	if !res.Found {
		t.Fatalf("type should resolve directly over its own constructor, got candidates %v", cands)
	}
	if res.QualifiedName != "App.Widget" {
		t.Fatalf("resolved to %q, want the class App.Widget (not its constructor)", res.QualifiedName)
	}
}

// TestSnippetByNameGenuinelyAmbiguousTypesStillBounce guards that the constructor
// collapse does NOT mask real ambiguity: two distinct same-named types remain a
// genuine choice the agent must disambiguate.
func TestSnippetByNameGenuinelyAmbiguousTypesStillBounce(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	a := []byte("namespace A;\n\npublic class Widget\n{\n    public Widget() { }\n}\n")
	b := []byte("namespace B;\n\npublic class Widget\n{\n    public Widget() { }\n}\n")
	if err := e.IndexFile(ctx, wt, "A.cs", a, 1, int64(len(a))); err != nil {
		t.Fatal(err)
	}
	if err := e.IndexFile(ctx, wt, "B.cs", b, 1, int64(len(b))); err != nil {
		t.Fatal(err)
	}
	res, cands, err := e.SnippetByName(ctx, wt, "Widget")
	if err != nil {
		t.Fatal(err)
	}
	if res.Found {
		t.Fatalf("two distinct Widget types must stay ambiguous, resolved to %q", res.QualifiedName)
	}
	// Exactly the two classes survive — both constructors collapse into their type.
	if len(cands) != 2 {
		t.Fatalf("want 2 type candidates, got %d: %v", len(cands), cands)
	}
	for _, c := range cands {
		if c.Kind != "class" {
			t.Errorf("candidate %q is %s, want the class (constructor should have collapsed)", c.QualifiedName, c.Kind)
		}
	}
}

func TestSnippetCarriesPath(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "a.go", "package p\nfunc Target() {}\n")

	r, cands, err := e.SnippetByName(ctx, wt, "Target")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Found || len(cands) != 0 {
		t.Fatalf("want unique hit, got found=%v cands=%+v", r.Found, cands)
	}
	if r.Path != "a.go" {
		t.Errorf("Path = %q, want a.go", r.Path)
	}
}

func TestOverloadSnippetCarriesPath(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "C.cs", "class C {\n  void Run(int a) {}\n  void Run(string b) {}\n}\n")

	r, cands, err := e.SnippetByName(ctx, wt, "C.Run")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Found || len(cands) != 0 {
		t.Fatalf("want merged overload set, got found=%v cands=%+v", r.Found, cands)
	}
	if r.Path != "C.cs" {
		t.Errorf("Path = %q, want C.cs", r.Path)
	}
}

func TestSnippetByNameMiss(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "a.go", "package p\n\nfunc Here() {}\n")
	src, _ := FSSource{Root: wt}.Read("a.go")
	if err := e.IndexFile(ctx, wt, "a.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	res, cands, err := e.SnippetByName(ctx, wt, "Nope")
	if err != nil {
		t.Fatalf("miss should not error: %v", err)
	}
	if res.Found || len(cands) != 0 {
		t.Errorf("miss should be empty, got res=%+v cands=%v", res, cands)
	}
}

func TestGoTypeSnippetIncludesTypeKeyword(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "t.go", "package p\n\n// Opts configures things.\ntype Opts struct {\n\tA int\n}\n")

	r, err := e.Snippet(ctx, wt, "t.go", "Opts")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Found {
		t.Fatal("Opts not found")
	}
	if !strings.HasPrefix(r.Snippet, "type Opts struct") {
		t.Errorf("snippet = %q, want it to start with `type Opts struct`", r.Snippet)
	}
}

func TestGoGroupedTypeSpecsKeepPerSpecSpans(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	indexInto(t, e, wt, "t.go", "package p\n\ntype (\n\tA struct{ X int }\n\tB struct{ Y int }\n)\n")

	r, err := e.Snippet(ctx, wt, "t.go", "A")
	if err != nil {
		t.Fatal(err)
	}
	if !r.Found {
		t.Fatal("A not found")
	}
	if strings.Contains(r.Snippet, "B struct") {
		t.Errorf("snippet = %q: grouped specs must stay per-spec, not widen to the whole block", r.Snippet)
	}
}

func TestSnippetResultFoundAndMiss(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "sample.go", "package p\n\nfunc Greet(name string) string {\n\treturn name\n}\n")
	src, _ := FSSource{Root: wt}.Read("sample.go")
	if err := e.IndexFile(ctx, wt, "sample.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}

	got, err := e.Snippet(ctx, wt, "sample.go", "Greet")
	if err != nil {
		t.Fatal(err)
	}
	if !got.Found || got.StartLine == 0 || got.Snippet == "" {
		t.Fatalf("found symbol: %+v", got)
	}

	miss, err := e.Snippet(ctx, wt, "sample.go", "DoesNotExist")
	if err != nil {
		t.Fatalf("miss should not error, got %v", err)
	}
	if miss.Found {
		t.Error("expected Found=false for unknown symbol")
	}
}

func TestSnippetSameLineOverloads(t *testing.T) {
	e, wt, ctx := newTestEngine(t), t.TempDir(), context.Background()
	indexInto(t, e, wt, "Calc.cs", "namespace N; class Calc { int Add(int n) => n + 1; long Add(long n) => n + 2; }")
	for _, path := range []string{"", "Calc.cs"} {
		r, _, err := e.LookupSnippet(ctx, wt, path, "Calc.Add")
		if err != nil || !r.Found || strings.Count(r.Snippet, "n + 1") != 1 || strings.Count(r.Snippet, "n + 2") != 1 || strings.Contains(r.Snippet, "class ") {
			t.Fatalf("path %q: overloads must each appear exactly once: %+v, %v", path, r, err)
		}
	}
}

func TestSnippetRefPinsOneDefinitionAndVersion(t *testing.T) {
	e, wt, ctx := newTestEngine(t), t.TempDir(), context.Background()
	const code = "namespace N; class A { int Run() => 1; } class B { int Run() => 2; }"
	indexInto(t, e, wt, "Run.cs", code)
	r, candidates, err := e.LookupSnippet(ctx, wt, "Run.cs", "Run")
	if err != nil || r.Found || len(candidates) != 2 {
		t.Fatalf("file still has two definitions: %+v %+v %v", r, candidates, err)
	}
	hits, err := e.SymbolsNamed(ctx, wt, []string{"N.B.Run"}, 1)
	if err != nil || len(hits) != 1 {
		t.Fatalf("search: %v %v", hits, err)
	}
	ref := hits[0].Ref()
	if ref == "" || ref != candidates[1].Ref {
		t.Fatalf("reference mismatch: %q %+v", ref, candidates)
	}
	r, _, err = e.SnippetByName(ctx, wt, ref)
	if err != nil || !r.Found || !strings.Contains(r.Snippet, "=> 2") || strings.Contains(r.Snippet, "=> 1") {
		t.Fatalf("wrong definition: %+v %v", r, err)
	}
	if ok, err := e.HasSymbol(ctx, wt, "Other.cs", ref); ok || err != nil {
		t.Fatalf("cross-file ref: %v %v", ok, err)
	}
	other := t.TempDir()
	indexInto(t, e, other, "Run.cs", code)
	if r, _, err := e.SnippetByName(ctx, other, ref); err != nil || r.Found {
		t.Fatalf("cross-worktree reference: %+v %v", r, err)
	}
	updated := strings.Replace(code, "=> 2", "=> 9", 1)
	writeFile(t, wt, "Run.cs", updated)
	for _, sym := range []string{ref, "B.Run"} {
		if r, _, err := e.SnippetByName(ctx, wt, sym); err == nil || r.Found || !strings.Contains(err.Error(), "reindex") {
			t.Fatalf("unindexed same-size edit returned %q: %+v %v", sym, r, err)
		}
	}
	indexInto(t, e, wt, "Run.cs", updated)
	if r, _, err := e.SnippetByName(ctx, wt, ref); err == nil || r.Found || !strings.Contains(err.Error(), "stale") {
		t.Fatalf("stale ref after reindex: %+v %v", r, err)
	}
	if r, _, err := e.SnippetByName(ctx, wt, "B.Run"); err != nil || !strings.Contains(r.Snippet, "=> 9") {
		t.Fatalf("fresh name: %+v %v", r, err)
	}
}

func TestDottedSymbolMatchIsLiteral(t *testing.T) {
	e, wt, ctx := newTestEngine(t), t.TempDir(), context.Background()
	indexInto(t, e, wt, "lib.rs", "mod core { struct Foo; impl Foo { fn get_x() {} } }")
	for _, sym := range []string{"foo::get_x", "Foo.get%x", "Foo.get__"} {
		if ok, err := e.HasSymbol(ctx, wt, "", sym); ok || err != nil {
			t.Errorf("unexpected match for %q: %v %v", sym, ok, err)
		}
	}
	if ok, err := e.HasSymbol(ctx, wt, "", "Foo::get_x"); !ok || err != nil {
		t.Fatalf("literal Rust suffix missed: %v %v", ok, err)
	}
}

func TestQualifiedSuffixWithDottedDeclarationName(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"api.cs":   []byte("namespace Acme.Payments.Api; class Ledger { void Read() {} }"),
		"other.cs": []byte("namespace Acme.Payments.ApiV2; class Other { void Read() {} }"),
	})
	for symbol, want := range map[string]bool{
		"Payments.Api": true, "ments.Api": false, "Payments.API": false,
		"Api.Ledger.Read": true, "Payments.Ledger.Read": false, "Api.Other.Read": false,
	} {
		ok, err := e.HasSymbol(t.Context(), wt, "", symbol)
		if err != nil || ok != want {
			t.Errorf("HasSymbol(%q) = %v, %v, want %v", symbol, ok, err, want)
		}
	}
	// The same query must remain correct during a bulk rebuild.
	if err := e.dropGraphSecondaryIndexes(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ok, err := e.HasSymbol(t.Context(), wt, "", "Payments.Api"); err != nil || !ok {
		t.Errorf("without indexes: %v, %v", ok, err)
	}
}
