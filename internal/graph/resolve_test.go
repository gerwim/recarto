package graph

import (
	"context"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

// Check the actual target and the number of source edges. An unresolved
// call is different from a missing call. Exercise both resolution paths.
func checkCallTarget(t *testing.T, files map[string]string, caller, name, wantPath string) {
	t.Helper()
	ctx := t.Context()
	e := newTestEngine(t)
	for path, code := range files {
		if err := e.IndexFile(ctx, "/wt", path, []byte(code), 1, int64(len(code))); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			code := []byte(files[caller] + "\n")
			if err := e.ReindexFileIncremental(ctx, "/wt", caller, code, 2, int64(len(code))); err != nil {
				t.Fatal(err)
			}
		}
		var n int
		var path string
		if err := e.st.DB.QueryRow(`
SELECT count(*), coalesce(min(dst.path),'')
  FROM edges ed
  JOIN files src ON src.id = ed.file_id
  LEFT JOIN nodes node ON node.id = ed.dst_node_id
  LEFT JOIN files dst ON dst.id = node.file_id
 WHERE src.path = ? AND ed.kind = 'calls' AND ed.dst_name = ?`, caller, name).Scan(&n, &path); err != nil {
			t.Fatal(err)
		}
		if n != 1 || path != wantPath {
			t.Errorf("%s: %s has %d calls to %s, resolved to %q, want one call to %q", stage, caller, n, name, path, wantPath)
		}
	}
}

func TestResolveLinksCallEdges(t *testing.T) {
	checkCallTarget(t, map[string]string{
		"a.go": "package p\nfunc A(){ B() }",
		"b.go": "package p\nfunc B(){}",
	}, "a.go", "B", "b.go")
}

func TestResolvePrefersSameFile(t *testing.T) {
	checkCallTarget(t, map[string]string{
		"a.go": "package p\nfunc A(){ Helper() }\nfunc Helper(){}",
		"b.go": "package p\nfunc Helper(){}",
	}, "a.go", "Helper", "a.go")
}

func TestResolvePrefersSameTopLevelDir(t *testing.T) {
	checkCallTarget(t, map[string]string{
		"auth/a.go":  "package p\nfunc A(){ Foo() }",
		"auth/b.go":  "package p\nfunc Foo(){}",
		"other/c.go": "package p\nfunc Foo(){}",
	}, "auth/a.go", "Foo", "auth/b.go")
}

func TestResolveDoesNotCrossLanguageFamily(t *testing.T) {
	// An external LINQ method and an identically named frontend function.
	checkCallTarget(t, map[string]string{
		"api/Svc.cs":     "namespace N;\nclass Svc {\n  void M() { x.Select(); }\n}",
		"web/select.tsx": "export function Select() {}",
	}, "api/Svc.cs", "Select", "")
	checkCallTarget(t, map[string]string{
		"run.go": "package p\nfunc Run() { helper() }",
		"util.c": "void helper(void) {}",
	}, "run.go", "helper", "")
}

func TestResolveWithinLanguageFamily(t *testing.T) {
	for _, tc := range []struct{ caller, use, callee, def string }{
		{"app.tsx", "export function Comp(){ helper(); }", "util.ts", "export function helper(){}"},
		{"app.vue", "<script setup lang=\"ts\">helper();</script>", "util.ts", "export function helper(){}"},
		{"app.jsx", "export function Comp(){ helper(); }", "util.svelte", "<script module>export function helper(){}</script>"},
		{"app.cpp", "void run() { helper(); }", "util.c", "void helper(void) {}"},
		{"app.m", "void run(void) { helper(); }", "util.c", "void helper(void) {}"},
		{"app.kt", "fun run() = Util.helper()\n", "Util.java", "class Util { static void helper() {} }"},
		{"App.java", "class App { void run() { util.helper(); } }", "Util.kt", "class Util {\n fun helper() {}\n}\n"},
		{"App.scala", "object App { def run() = Util.helper() }", "Util.java", "class Util { static void helper() {} }"},
	} {
		t.Run(tc.caller, func(t *testing.T) {
			checkCallTarget(t, map[string]string{tc.caller: tc.use, tc.callee: tc.def}, tc.caller, "helper", tc.callee)
		})
	}
}

// TestResolveS6ImplicitCtorBindsType: `new Foo()` on a class with no explicit
// constructor emits a calls edge named after the type that no callable-binding
// strategy (S1–S5) can resolve; S6 must bind it to the type declaration itself.
func TestResolveS6ImplicitCtorBindsType(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	src := []byte("namespace N;\nclass Foo { }\nclass Svc { void M() { var x = new Foo(); } }")
	if err := e.IndexFile(ctx, "/wt", "Svc.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	got := candidateTargets(t, e, "Foo", "")
	if got["N.Foo"] != "ctor" {
		t.Errorf("new Foo() should bind ctor to the class N.Foo; got %v", got)
	}
	var qn, method string
	if err := e.st.DB.QueryRow(`
SELECT n.qualified_name, ec.method FROM edges ed
  JOIN nodes n ON n.id = ed.dst_node_id
  JOIN edge_candidates ec ON ec.edge_id = ed.id AND ec.dst_node_id = ed.dst_node_id
 WHERE ed.kind='calls' AND ed.dst_name='Foo'`).Scan(&qn, &method); err != nil {
		t.Fatal(err)
	}
	if qn != "N.Foo" || method != "ctor" {
		t.Errorf("denormalized new Foo() = %q via %q, want N.Foo via ctor", qn, method)
	}
}

// TestResolveS6SkipsCSharpMemberCall: C# constructs only via `new`, so
// items.Add(x) is never a constructor call of a class named Add, while every
// `new` form — bare, namespace-qualified, generic and both — still binds.
func TestResolveS6SkipsCSharpMemberCall(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	src := []byte("namespace N;\nclass Add { }\nclass Rep<T> { }\n" +
		"class Svc { void M() { items.Add(1); var a = new Add(); var b = new N.Add(); " +
		"var c = new Rep<int>(); var d = new N.Rep<int>(); } }")
	if err := e.IndexFile(ctx, "/wt", "Svc.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	if got := candidateTargets(t, e, "Add", "items"); len(got) != 0 {
		t.Errorf("items.Add(1) should not bind to class Add; got %v", got)
	}
	// Only the qualified forms should retain a namespace in dst_recv.
	// All four constructor calls must resolve to the declaration in N.
	for _, name := range []string{"Add", "Rep"} {
		for _, qualifier := range []string{"", "N"} {
			var count int
			if err := e.st.DB.QueryRow(`
SELECT COUNT(*) FROM edges ed
  JOIN edge_candidates ec ON ec.edge_id = ed.id AND ec.dst_node_id = ed.dst_node_id
  JOIN nodes n ON n.id = ed.dst_node_id
 WHERE ed.kind = 'calls' AND ed.syntax='new' AND ed.dst_name = ? AND ed.dst_recv = ?
   AND ec.method = 'ctor' AND n.qualified_name = 'N.' || ?`, name, qualifier, name).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 1 {
				t.Errorf("new %s() with qualifier %q: got %d resolved constructor edges, want one", name, qualifier, count)
			}
		}
	}
}

// TestResolveS6ReceiverConstructsOutsideCSharp: the `new` rule is C#-only. These
// languages construct through a receiver, so S6 still binds them.
func TestResolveS6ReceiverConstructsOutsideCSharp(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	files := map[string]string{
		"m.py": "class Cls:\n    pass\n\ndef go(mod):\n    mod.Cls()\n",
		"m.rs": "struct Point(i32);\nfn make() -> Point { m::Point(1) }\n",
	}
	for path, src := range files {
		if err := e.IndexFile(ctx, "/wt", path, []byte(src), 1, int64(len(src))); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, recv, target string }{
		{"Cls", "mod", "Cls"},
		{"Point", "m", "Point"},
	} {
		if got := candidateTargets(t, e, tc.name, tc.recv); got[tc.target] != "ctor" {
			t.Errorf("%s.%s should bind ctor to %s; got %v", tc.recv, tc.name, tc.target, got)
		}
	}
}

// TestResolveS6SuppressedByEarlierCandidate: S6's NOT EXISTS keeps it strictly a
// fallback — an edge that already earned a candidate (here an S5 name match to a
// same-named method) must NOT also gain a 'ctor' candidate to the same-named type.
func TestResolveS6SuppressedByEarlierCandidate(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	// class Widget (an S6 target) and method Widget() (an S5 target) share the name.
	// unknownVar.Widget() has no resolvable receiver type, so S2–S4 miss and S5 binds
	// it by name to Helper.Widget; S6 must then be suppressed.
	src := []byte("namespace N;\n" +
		"class Widget { }\n" +
		"class Helper { public void Widget() {} }\n" +
		"class Svc { void M() { unknownVar.Widget(); } }")
	if err := e.IndexFile(ctx, "/wt", "Svc.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	got := candidateTargets(t, e, "Widget", "unknownVar")
	if got["N.Helper.Widget"] != "name" {
		t.Errorf("unknownVar.Widget() should bind name to N.Helper.Widget; got %v", got)
	}
	for qn, method := range got {
		if method == "ctor" {
			t.Errorf("S6 must be suppressed when a candidate already exists; got ctor -> %q", qn)
		}
	}
}

// Construction is restricted to the caller's language family.
func TestResolveS6DoesNotCrossLanguageFamilies(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	cs := []byte("namespace N;\nclass Svc { void M() { var x = new Widget(); } }")
	if err := e.IndexFile(ctx, "/wt", "api/Svc.cs", cs, 1, int64(len(cs))); err != nil {
		t.Fatal(err)
	}
	ts := []byte("export class Widget {}")
	if err := e.IndexFile(ctx, "/wt", "web/widget.tsx", ts, 1, int64(len(ts))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	if got := candidateTargets(t, e, "Widget", ""); len(got) != 0 {
		t.Errorf("C# new Widget() must not bind to a cross-language type; got %v", got)
	}
	var dst string
	if err := e.st.DB.QueryRow(`
SELECT COALESCE(dst_node_id,'') FROM edges WHERE kind='calls' AND dst_name='Widget'`).Scan(&dst); err != nil {
		t.Fatal(err)
	}
	if dst != "" {
		t.Errorf("cross-language new Widget() resolved to %q, want unresolved", dst)
	}
}

// TestResolveS6MultipleTypesKeepAllCandidates: two same-name types in the same
// language both stand in for their implicit constructor, so a `new Widget()` with
// no resolvable single target keeps BOTH ctor candidate rows (the denormalize then
// picks one winner by locality).
func TestResolveS6MultipleTypesKeepAllCandidates(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	a := []byte("namespace A;\nclass Widget { }")
	if err := e.IndexFile(ctx, "/wt", "a/A.cs", a, 1, int64(len(a))); err != nil {
		t.Fatal(err)
	}
	b := []byte("namespace B;\nclass Widget { }")
	if err := e.IndexFile(ctx, "/wt", "b/B.cs", b, 1, int64(len(b))); err != nil {
		t.Fatal(err)
	}
	svc := []byte("namespace S;\nclass Svc { void M() { var x = new Widget(); } }")
	if err := e.IndexFile(ctx, "/wt", "s/Svc.cs", svc, 1, int64(len(svc))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	got := candidateTargets(t, e, "Widget", "")
	if got["A.Widget"] != "ctor" || got["B.Widget"] != "ctor" {
		t.Errorf("new Widget() should keep both A.Widget and B.Widget ctor candidates; got %v", got)
	}
	if len(got) != 2 {
		t.Errorf("want exactly 2 ctor candidates, got %d: %v", len(got), got)
	}
}

// TestResolveDenormalizeFoldMatchesTierOrder is the differential guard for the
// fold-based denormalize: with candidates spanning several tiers on different
// edges, edges.dst_node_id must land on the documented winner —
// (confidence DESC, same-file, same-top-dir, path, start, id).
func TestResolveDenormalizeFoldMatchesTierOrder(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()

	// Edge 1 (multi-tier, S1 self 0.95 beats S3 static 0.9): inside Svc, a bare
	// Run() binds S1 to the sibling Svc.Run; Svc.Run() (static, same-name method on
	// a same-name type reference) is a lower-confidence competitor. The winner must
	// be the S1 self candidate.
	multi := []byte("namespace N;\n" +
		"class Svc { void Run() {} void M() { Run(); Svc.Run(); } }")
	if err := e.IndexFile(ctx, "/wt", "svc.cs", multi, 1, int64(len(multi))); err != nil {
		t.Fatal(err)
	}
	// Edge 2 (S5-only, same-file beats cross-dir): two funcs named Pick; the caller
	// shares a file with one of them, so locality must pick the same-file target.
	sameFile := []byte("package p\nfunc Caller(){ Pick() }\nfunc Pick(){}\n")
	if err := e.IndexFile(ctx, "/wt", "pkg/local.go", sameFile, 1, int64(len(sameFile))); err != nil {
		t.Fatal(err)
	}
	crossDir := []byte("package p\nfunc Pick(){}\n")
	if err := e.IndexFile(ctx, "/wt", "other/remote.go", crossDir, 1, int64(len(crossDir))); err != nil {
		t.Fatal(err)
	}
	// Edge 3 (S6-only): new Gadget() with no explicit ctor binds to the class.
	ctor := []byte("namespace G;\nclass Gadget { }\nclass Use { void M() { var x = new Gadget(); } }")
	if err := e.IndexFile(ctx, "/wt", "gadget.cs", ctor, 1, int64(len(ctor))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}

	winnerOf := func(dstName, recv string) (qn, method, path string) {
		t.Helper()
		if err := e.st.DB.QueryRow(`
SELECT n.qualified_name, COALESCE(ec.method,''), f.path
  FROM edges ed
  JOIN nodes n ON n.id = ed.dst_node_id
  JOIN files f ON f.id = n.file_id
  LEFT JOIN edge_candidates ec ON ec.edge_id = ed.id AND ec.dst_node_id = ed.dst_node_id
 WHERE ed.kind='calls' AND ed.dst_name=? AND ed.dst_recv=?`, dstName, recv).Scan(&qn, &method, &path); err != nil {
			t.Fatalf("winner %s.%s: %v", recv, dstName, err)
		}
		return
	}

	if qn, method, _ := winnerOf("Run", ""); qn != "N.Svc.Run" || method != "self" {
		t.Errorf("edge1 winner = %q via %q, want N.Svc.Run via self (highest confidence)", qn, method)
	}
	if _, method, path := winnerOf("Pick", ""); path != "pkg/local.go" || method != "name" {
		t.Errorf("edge2 winner path = %q via %q, want pkg/local.go via name (same-file locality)", path, method)
	}
	if qn, method, _ := winnerOf("Gadget", ""); qn != "G.Gadget" || method != "ctor" {
		t.Errorf("edge3 winner = %q via %q, want G.Gadget via ctor", qn, method)
	}
}

// TestResolveLeavesNoForeignKeyViolations is the safety net for WriteTxBulk running
// the resolve transaction with foreign keys OFF: after a full resolve, an integrity
// check of edge_candidates must report zero orphaned rows.
func TestResolveLeavesNoForeignKeyViolations(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	src := []byte("namespace N;\n" +
		"class Dep { public void Run() {} }\n" +
		"class Svc { private readonly Dep _dep; void M() { _dep.Run(); var x = new Dep(); } }")
	if err := e.IndexFile(ctx, "/wt", "Svc.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	rows, err := e.st.DB.Query(`PRAGMA foreign_key_check(edge_candidates)`)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, rows)
	if rows.Next() {
		t.Fatal("PRAGMA foreign_key_check(edge_candidates) reported orphaned rows after resolve")
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

func TestCSharpExternAliasTargets(t *testing.T) {
	files := map[string]string{
		"main.cs": `extern alias Api;
using Item = Api::Services.Job;
class Program {
	void Run(Item job) {
		Api::Services.Helper.Start();
		new Api::Services.Job();
		job.Execute();
		Item.Create().Complete();
	}
}`,
		"other.cs": `namespace Api.Services;
class Helper { public static void Start() {} }
class Job { public void Execute() {} }`,
		"service.cs": `namespace Services;
class Helper { public static void Start() {} }
class Job { public void Execute() {} public static Job Create() => new Job(); public void Complete() {} }`,
	}
	for _, name := range []string{"Start", "Job", "Execute", "Create", "Complete"} {
		checkCallTarget(t, files, "main.cs", name, "service.cs")
	}
}

func TestCSharpRootedTypeDoesNotBindToNestedType(t *testing.T) {
	files := map[string]string{
		"main.cs": `using Work = global::Job;
class Program : global::Base {
	void Run(Work job) {
		global::Helper.Start();
		new global::Job();
		job.Execute();
		this.RunBase();
	}
}`,
		"other.cs": `namespace Api;
class Helper { public static void Start() {} }
class Job { public Job() {} public void Execute() {} }
class Base { public void RunBase() {} }`,
	}
	for _, name := range []string{"Start", "Job", "Execute"} {
		checkCallTarget(t, files, "main.cs", name, "")
	}
	files["service.cs"] = `class Helper { public static void Start() {} }
class Job { public Job() {} public void Execute() {} }
class Base { public void RunBase() {} }`
	for _, name := range []string{"Start", "Job", "Execute", "RunBase"} {
		checkCallTarget(t, files, "main.cs", name, "service.cs")
	}
}
