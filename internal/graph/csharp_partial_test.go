package graph

import "testing"

func TestCSharpPartialSiblings(t *testing.T) {
	for _, tc := range []struct{ name, call, other, part string }{
		{"bare", "partial class S { void Run() { Act(); } }", "class Else { void Act(){} }", "partial class S { void Act() {} }"},
		{"this", "partial record S { void Run() { this.Act(); } }", "partial record T { void Act(){} }", "partial record S { void Act() {} }"},
		{"generic", "partial class S<T> { void Run() { Act(); } }", "partial class S { void Act(){} }", "partial class S<T> { void Act() {} }"},
		{"outer", "partial class Outer<T> { partial class S { void Run(){ Act(); } } }",
			"partial class Outer { partial class S { void Act() {} } }", "partial class Outer<T> { partial class S { void Act() {} } }"},
		{"namespace", "partial struct S { void Run() { Act(); } }", "namespace Inner { partial struct S { void Act(){} } }", "partial struct S { void Act() {} }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checkCallTarget(t, map[string]string{
				"request.cs": "namespace N; " + tc.call,
				"a.cs":       "namespace N; " + tc.other,
				"z.cs":       "namespace N; " + tc.part,
			}, "request.cs", "Act", "z.cs")
		})
	}
}

func TestCSharpPartialEditUpdatesSiblingCall(t *testing.T) {
	// Keep Tick public so it remains a name-only candidate when the declarations separate.
	const body = "class Worker { public void Tick(){} }"
	e, wt := indexedWorktree(t, map[string][]byte{
		"a.cs":    []byte("namespace N; partial class Worker { void Run(){ Tick(); } }"),
		"part.cs": []byte("namespace N; " + body),
	})
	check := func(want string) {
		t.Helper()
		got := candidateTargets(t, e, "Tick", "")
		if len(got) != 1 || got["N.Worker.Tick"] != want {
			t.Errorf("want %s binding, got %v", want, got)
		}
	}
	change := func(modifier string) {
		t.Helper()
		src := []byte("namespace N; " + modifier + body)
		if err := e.ReindexFileIncremental(t.Context(), wt, "part.cs", src, 2, int64(len(src))); err != nil {
			t.Fatal(err)
		}
	}
	check("name")
	change("partial ")
	check("self")
	change("file partial ")
	check("name")
	change("partial ")
	check("self")
	change("")
	check("name")
}

func TestCSharpPartialIsolation(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"x.cs": []byte("namespace N; partial class Worker { void Run(){ Tick(); } }"),
		"b.cs": []byte("namespace M; partial class Worker { public void Tick(){} }"),
	})
	other := []byte("namespace N; partial class Worker { public void Tick(){} }")
	if err := e.IndexFile(t.Context(), t.TempDir(), "other.cs", other, 1, int64(len(other))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		got := candidateTargets(t, e, "Tick", "")
		if len(got) != 1 || got["M.Worker.Tick"] != "name" {
			t.Errorf("crossed a worktree or namespace: %v", got)
		}
		reindexFile(t, e, wt, "x.cs")
	}
}

func TestCSharpPartialHierarchy(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"api.cs":   []byte("namespace N; interface IJob { void Run(); }"),
		"job.cs":   []byte("namespace N; partial class Job : Base, IJob {} partial class Base {}"),
		"part.cs":  []byte("namespace N; partial class Job { public void Run(){ base.Check(); } }"),
		"base.cs":  []byte("namespace N; partial class Base { protected void Check(){} }"),
		"call.cs":  []byte("namespace N; class Use { void Call(IJob job){ job.Run(); } }"),
		"other.cs": []byte("namespace N; partial class Job<T> { public void Run(){} }"),
	})
	ctx := t.Context()
	check := func(stage string) {
		t.Helper()
		var count, matched int
		if err := e.st.DB.QueryRow(`SELECT COUNT(*),coalesce(sum(f.path='part.cs'),0) FROM edge_candidates ec JOIN edges ed ON ed.id=ec.edge_id
   JOIN nodes n ON n.id=ec.dst_node_id JOIN files f ON f.id=n.file_id
   WHERE ed.dst_recv='job' AND ed.dst_name='Run' AND ec.method='iface'`).Scan(&count, &matched); err != nil || count != 1 || matched != 1 {
			t.Errorf("%s interface dispatch got %d: %v", stage, count, err)
		}
		if got := candidateTargets(t, e, "Check", "base"); len(got) != 1 || got["N.Base.Check"] != "typed" {
			t.Errorf("%s inherited base: %v", stage, got)
		}
	}
	check("full")
	reindexFile(t, e, wt, "part.cs")
	reindexFile(t, e, wt, "call.cs")
	check("incremental")
	defs, _, err := definitions(ctx, e.st.DB, wt, "part.cs", "N.Job")
	if err != nil || len(defs) != 1 {
		t.Fatalf("definition %+v %v", defs, err)
	}
	up, err := e.Implementations(ctx, wt, defs[0].Ref, "up", 10)
	if err != nil || len(up) != 2 || up[0].Name != "Base" || up[1].Name != "IJob" {
		t.Fatalf("bases %+v %v", up, err)
	}
}
