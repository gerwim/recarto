package graph

import (
	"context"
	"maps"
	"testing"
)

// Use the candidate table, not just the highest-ranked target. A false match
// there also appears as a spurious caller in reverse traces.
func TestMemberResolution(t *testing.T) {
	for _, tc := range []struct {
		path, source, name, recv string
		want                     map[string]string
	}{
		{"static.cs", `class Utility { public static bool Contains(string s) => true; }
class Item { public string Contains => ""; }
class Lookup { bool Run(string s) => s.Contains("hello"); }`, "Contains", "s", nil},
		{"external.cs", `class Message { public void Serialize() {} }
class App { void Save(object value) { JsonSerializer.Serialize(value); } }`, "Serialize", "JsonSerializer", nil},
		{"predefined.cs", `class Item { public bool Equals(Item other) => true; }
class App { bool Test(string a,string b) => string.Equals(a,b); }`, "Equals", "string", nil},
		{"member-type.cs", `class Wrong { public void Read(){} }
class Reader { public void Read(){} }
class App { Reader Wrong { get; set; } void Run() { Wrong.Read(); } }`, "Read", "Wrong", map[string]string{"Reader.Read": "typed"}},
		{"member-ext.cs", `static class Extension { public static void Read(this Reader r){} }
class App { Reader Target { get; set; } void Run() { Target.Read(); } }`, "Read", "Target", map[string]string{"Extension.Read": "name"}},
		{"type_path.rs", `fn new() {}
fn run() { let x = Arc::new(1); }`, "new", "Arc", nil},
		{"macro_type.rs", `fn new() {}
fn run() { check!(Arc::new(1)); }`, "new", "Arc", nil},
		{"collection.cs", `class Scene { public void Add(int x) {} }
class App { void Run(List<int> items) { items.Add(42); } }`, "Add", "items", nil},
		{"top-level.cs", `var items = new List<int>();
items.Add(42);
class Scene { public void Add(int x) {} }`, "Add", "items", nil},
		{"top-level.py", "class Box:\n    def read(self): pass\nclass Wrong:\n    def read(self): pass\nb = Box()\nb.read()", "read", "b", map[string]string{"Box.read": "typed"}},
		{"top-level.ts", `class Box { read(){} }
class Wrong { read(){} }
const b = new Box(); b.read()`, "read", "b", map[string]string{"Box.read": "typed"}},
		{"global-end.cs", `void Read() {}
class App { void Read() {} void Work() { Read(); } }`, "Read", "", map[string]string{"App.Read": "self"}},
		{"path.rs", `fn spawn() {}
struct Command;
impl Command { fn spawn(&self) {} }
fn run() { tokio::spawn(); }`, "spawn", "tokio", map[string]string{"spawn": "name"}},
		{"macro_path.rs", `struct Command;
impl Command { fn spawn(&self) {} }
fn run() { check!(tokio::spawn()); }`, "spawn", "tokio", nil},
		{"dot.rs", `fn read() {}
struct Reader;
impl Reader { fn read(self: Pin<&mut Self>) {} }
fn run(x: External) { x.read(); }`, "read", "x", map[string]string{"Reader.read": "name"}},
		{"associated.rs", `struct Task;
impl Task { fn spawn() {} }
fn run(task: Task) { task.spawn(); }`, "spawn", "task", nil},
		{"macro_dot.rs", `fn spawn() {}
struct Task;
impl Task { fn spawn() {} }
fn run(task: Task) { check!(task.spawn()); }`, "spawn", "task", nil},
		{"trait_alias.rs", `use crate::Read as R;
trait Read { fn read(&self); }
struct Reader;
impl Read for Reader { fn read(&self) {} }
struct Unrelated;
impl Unrelated { fn read(&self) {} }
fn run<T: R>(item: &T) { item.read(); }`, "read", "item", map[string]string{"Read.read": "typed", "Reader.read": "iface"}},
		{"alias_local.rs", `use crate::utils::ping as local;
fn caller() { fn local() {} local(); }`, "local", "", map[string]string{"caller.local": "local"}},
		{"where_path.rs", `trait Build { fn make() -> Self; }
trait Wrong { fn make() -> Self; }
fn other<T: Wrong>() {}
fn create<T>() where T: Build { T::make(); }`, "make", "T", map[string]string{"Build.make": "typed"}},
		{"fn_alias.rs", `fn ping() {}
fn run() { check!(do_ping()); }
use crate::ping as do_ping;`, "ping", "", map[string]string{"ping": "name"}},
		{"alias_path.rs", `struct Service;
impl Service { fn create() -> Self { Service } }
use crate::Service as Client;
fn run() { Client::create(); }`, "create", "Client", map[string]string{"Service.create": "typed"}},
		{"bound_path.rs", `trait Build { fn make() -> Self; }
struct Item;
impl Build for Item { fn make() -> Self { Item } }
fn create<T: Build>() { T::make(); }`, "make", "T", map[string]string{"Build.make": "typed", "Item.make": "iface"}},
		{"construct.rs", `struct Point(i32);
fn run(m: External) { m.Point(1); }`, "Point", "m", nil},
		{"blocks.rs", `struct Box {}
impl Box { fn read(&self) {} }
struct Other {}
impl Other { fn read(&self) {} }
fn run(item: Box) { { let item = Other {}; } item.read(); }`, "read", "item", map[string]string{"Box.read": "typed"}},
		{"blocks.go", `package demo
type Box struct{}
type Other struct{}
func (b Box) Read(){}
func (o Other) Read(){}
func run(item Box){ if item := (Other{}); true { _ = item }; item.Read() }`, "Read", "item", map[string]string{"Box.Read": "typed"}},
		{"blocks.ts", `class Box { read(){} }
class Other { read(){} }
function run(item: Box) { { const item = new Other() } item.read() }`, "read", "item", map[string]string{"Box.read": "typed"}},
		{"blocks.js", `class Box { read(){} }
class Other { read(){} }
function run(){ const item = new Box(); { let item = new Other() } item.read() }`, "read", "item", map[string]string{"Box.read": "typed"}},
		{"initializer.rs", `struct Box {}
impl Box { fn read(&self) -> Other { Other {} } }
struct Other {}
impl Other { fn read(&self) {} }
fn run(item: Box) { let item: Other = item.read(); }`, "read", "item", map[string]string{"Box.read": "typed"}},
		{"new.go", `package demo
type Box struct{}
type Other struct{}
func (b Box) Read(){}
func (o Other) Read(){}
func run(){ o, item := Other{}, new(Box); _ = o; item.Read() }`, "Read", "item", map[string]string{"Box.Read": "typed"}},
		{"locals.go", `package demo
type Box struct{}
type Other struct{}
func (b Box) Read(){}
func (o Other) Read(){}
func run(item Box){ {var item Other; _ = item}; item.Read() }`, "Read", "item", map[string]string{"Box.Read": "typed"}},
		{"blocks.cs", `class Box { public void Read(){} }
class Wrong { public void Read(){} }
class App { void Work(){ { var b = new Wrong(); } { var b = new Box(); b.Read(); } } }`, "Read", "b", map[string]string{"Box.Read": "typed"}},
		{"field.cs", `class Box { public void Read(){} }
class Wrong { public void Read(){} }
class App { Box item; void Work(Wrong item) { this.item!.Read(); } }`, "Read", "this.item", map[string]string{"Box.Read": "typed"}},
		{"parameter.cs", `class Box { public void Read(){} }
class Wrong { public void Read(){} }
class App { Wrong item; void Work(Box item) { item.Read(); } }`, "Read", "item", map[string]string{"Box.Read": "typed"}},
		{"inherited.cs", `namespace N;
class Parent { public void Read() {} }
class Child : Parent {}
class Other { public void Read() {} }
class App { void Run(N.Child item) { item.Read(); } }`, "Read", "item", map[string]string{"N.Parent.Read": "typed"}},
		{"base.cs", `class Parent { public virtual void Read() {} }
class Child : Parent { public override void Read() { base.Read(); } }
class Other { public void Read() {} }`, "Read", "base", map[string]string{"Parent.Read": "typed"}},
		{"explicit-this.cs", `class Base { protected void Read() {} }
class Other { public void Read() {} }
class Child : Base { void Work(){ this.Read(); } }`, "Read", "this", map[string]string{"Base.Read": "typed"}},
		{"implicit-this.cs", `class Base { protected void Read() {} }
class Other { public void Read() {} }
class Child : Base { void Work(){ Read(); } }`, "Read", "", map[string]string{"Base.Read": "typed"}},
		{"implicit-override.cs", `class Parent { public virtual void Read() {} }
class Child : Parent { public override void Read() {} void Work(){ Read(); } }`, "Read", "", map[string]string{"Child.Read": "self"}},
		{"implicit-local.cs", `class Parent { protected void Read() {} }
class Child : Parent { void Work(){ void Read(){} Read(); } }`, "Read", "", map[string]string{"Child.Work.Read": "local"}},
		{"base-interface.cs", `interface IReader { void Read(); }
class Parent { public virtual void Read() {} }
class Child : Parent, IReader { public override void Read() { base.Read(); } }`, "Read", "base", map[string]string{"Parent.Read": "typed"}},
		{"qualified-typed.cs", `namespace Ns.A_B { class Box { public void Read() {} } }
namespace Ns.AxB { class Box { public void Read() {} } }
namespace Ns.a_b { class Box { public void Read() {} } }
namespace Ns { class Work { void Go(A_B.Box box){box.Read();} } }`, "Read", "box", map[string]string{"Ns.A_B.Box.Read": "typed"}},
		{"qualified-static.cs", `namespace Ns.A_B { class Box { public static void Read() {} } }
namespace Ns.AxB { class Box { public static void Read() {} } }
namespace Ns.a_b { class Box { public static void Read() {} } }
namespace Ns { class Work { void Go(){A_B.Box.Read();} } }`, "Read", "A_B.Box", map[string]string{"Ns.A_B.Box.Read": "static"}},
		{"qualified-interface.cs", `namespace Wrong { interface IReader { void Read(); } }
namespace Right {
 interface IReader { void Read(); }
 class FileReader : Right.IReader { public void Read(){} }
 class Work { void Go(Right.IReader r) { r.Read(); } }
}`, "Read", "r", map[string]string{"Right.IReader.Read": "typed", "Right.FileReader.Read": "iface"}},
		{"unresolved-base.cs", `class App : External { void Run() {base.Do();} }
class Other { public void Do() {} }`, "Do", "base", nil},
		{"static-positive.cs", `class Utility { public static bool Contains(string s) => true; }
class Lookup { bool Run(string s) => Utility.Contains(s); }`, "Contains", "Utility", map[string]string{"Utility.Contains": "static"}},
		{"extension.cs", `static class Extensions { public static int Twice(this int x) => x+x; }
class Lookup { int Run(int x) => x.Twice(); }`, "Twice", "x", map[string]string{"Extensions.Twice": "name"}},
		{"generic-static.cs", `namespace Ns { class Box<T> { public static void Read() {} } }
class Work { void Go() { global::Ns.Box<int>.Read(); } }`, "Read", "Ns.Box", map[string]string{"Ns.Box.Read": "static"}},
		{"using.cs", `using Alias = global::Right.Box<int>;
namespace Wrong { class Box { public void Read(){} } }
namespace Right { class Box<T> { public void Read(){} } }
class Work { void Go(Alias item){ item.Read(); }}`, "Read", "item", map[string]string{"Right.Box.Read": "typed"}},
		{"using-namespace.cs", `using Other = Right;
namespace Wrong { class Box { public void Read(){} } }
namespace Right { class Box { public void Read(){} } }
class Work { void Go(Other::Box item){ item.Read(); }}`, "Read", "item", map[string]string{"Right.Box.Read": "typed"}},
		{"using-creation.cs", `using Local = Right.Box;
namespace Wrong { class Box {} }
namespace Right { class Box {} }
class App { object Create() => new Local(); }`, "Box", "Right", map[string]string{"Right.Box": "ctor"}},
		{"initializer.cs", `class Other { public void Read(){} }
class Box { public void Read(){} }
class App { void Go(){ new Box().Read(); }}`, "Read", "new Box()", map[string]string{"Box.Read": "typed"}},
		{"cast.cs", `class Other { public void Read(){} }
class Box { public void Read(){} }
class App { void Go(object obj){ ((Box)obj).Read(); }}`, "Read", "((Box)obj)", map[string]string{"Box.Read": "typed"}},
		{"as.cs", `class Other { public void Read(){} }
class Box { public void Read(){} }
class App { void Go(object obj){ (obj as Box)?.Read(); }}`, "Read", "(obj as Box)", map[string]string{"Box.Read": "typed"}},
		{"pattern.cs", `class Other { public void Read(){} }
class Box { public void Read(){} }
class App { void Go(object obj){ if (obj is Box b) b.Read(); }}`, "Read", "b", map[string]string{"Box.Read": "typed"}},
		{"foreach.cs", `class Other { public void Read(){} }
class Box { public void Read(){} }
class App { void Go(Box[] items){ foreach (Box b in items) b.Read(); }}`, "Read", "b", map[string]string{"Box.Read": "typed"}},
		{"qualified-creation.cs", `namespace Wrong { class Box { public Box(){} } }
namespace Right { class Box { public Box(){} } }
class App { object Create() => new global::Right.Box(); }`, "Box", "Right", map[string]string{"Right.Box.Box": "name"}},
		{"qualified-new.cs", `namespace Wrong { class Box { public Box(){} } }
namespace Right { class Box {} }
class App { Right.Box Value { get; set; } = new(); }`, "Box", "Right", map[string]string{"Right.Box": "ctor"}},
		{"parameter-property.ts", `interface Reader { read():void }
class App { constructor(private readonly io: Reader) {} run() { this.io.read() } }
class Wrong { read(){} }`, "read", "this.io", map[string]string{"Reader.read": "typed"}},
		{"constructor.cs", `class Report {}
class Factory { object Report()=>null; object Make()=>new Report(); }`, "Report", "", map[string]string{"Report": "ctor"}},
		{"nullable.cs", `class Box<T> { public void Read<U>() {} }
class Other { public void Read<U>() {} }
class Lookup { void Run(Box<int>? b) { b?.Read<string>(); } }`, "Read", "b", map[string]string{"Box.Read": "typed"}},
		{"dispatch.ts", `interface Reader<T> { read(): T }
class Source implements Reader<string> {read(){return "x"}}
class Other { read(){} }
function run(x: Reader<string>) {x.read()}`, "read", "x", map[string]string{"Reader.read": "typed", "Source.read": "iface"}},
		{"receiver.js", `class Box { read(){} }
class Other { read(){} }
function run(){ const b = new Box(); b.read() }`, "read", "b", map[string]string{"Box.read": "typed"}},
		{"bare.tsx", `function read() {}
class Other { read(){} run(){read()} }`, "read", "", map[string]string{"read": "name"}},
		{"nullable.ts", `class Box { read(){} }
class Other { read(){} }
function run(b: Box | null | undefined) { b?.read() }`, "read", "b", map[string]string{"Box.read": "typed"}},
		{"static.ts", `class Legacy { static read() {} }
function run(item: External) {item.read()}`, "read", "item", nil},
		{"static.js", `class Box { static read(){} }
function run(){ Box.read() }`, "read", "Box", map[string]string{"Box.read": "static"}},
		{"shadow.cs", `class A {
void Read() {}
void Run() { void Read() {} Read(); }
}`, "Read", "", map[string]string{"A.Run.Read": "local"}},
		{"shadow.rs", `fn read() {} fn run() { fn read() {} read(); }`, "read", "", map[string]string{"run.read": "local"}},
		{"shadow.py", "def read(): pass\ndef run():\n    def read(): pass\n    read()", "read", "", map[string]string{"run.read": "local"}},
		{"shadow.ts", `function read(){} function run(){ const read=()=>1; read() }`, "read", "", map[string]string{"run.read": "local"}},
		{"field.swift", `class Reader { func read() {} }
class Other { func read() {} }
class View {
   let source: Reader
   init(source: Reader) { self.source = source }
   func run() { self.source.read() }
}`, "read", "source", map[string]string{"Reader.read": "typed"}},
		{"generic.go", "package demo\ntype Box[T any] struct{}\nfunc (b *Box[T]) Step(){ b.Read() }\nfunc (b Box[T]) Read(){}\n", "Read", "b", map[string]string{"Box.Read": "typed"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			ctx := context.Background()
			e := newTestEngine(t)
			code := []byte(tc.source)
			if err := e.IndexFile(ctx, "/wt", tc.path, code, 1, int64(len(code))); err != nil {
				t.Fatal(err)
			}
			if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
				t.Fatal(err)
			}
			check := func(stage string) {
				t.Helper()
				var n int
				if err := e.st.DB.QueryRow("SELECT COUNT(*) FROM edges WHERE kind='calls' AND dst_name=? AND dst_recv=?", tc.name, tc.recv).Scan(&n); err != nil || n != 1 {
					t.Fatalf("%s: call %s.%s: got %d edges, want one (error %v)", stage, tc.recv, tc.name, n, err)
				}
				if got := candidateTargets(t, e, tc.name, tc.recv); !maps.Equal(got, tc.want) {
					t.Errorf("%s: %s.%s targets = %v, want %v", stage, tc.recv, tc.name, got, tc.want)
				}
			}
			check("full")
			code = append(code, '\n')
			if err := e.ReindexFileIncremental(ctx, "/wt", tc.path, code, 2, int64(len(code))); err != nil {
				t.Fatal(err)
			}
			check("incremental")
		})
	}
}

func TestLocalFunctionVisibility(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	const path = "Calls.cs"
	source := []byte(`class Calls {
 void Work() { { void Next() {} Next(); } { void Next() {} Next(); } }
 void Outside(dynamic builder) { builder.Property("id"); }
}`)
	for file, code := range map[string][]byte{
		path:    source,
		"ci.cs": []byte("string Property(string name) => name; Property(\"title\");"),
	} {
		if err := e.IndexFile(ctx, "/wt", file, code, 1, int64(len(code))); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			source = append([]byte("// shift every offset\n"), source...)
			if err := e.ReindexFileIncremental(ctx, "/wt", path, source, 2, int64(len(source))); err != nil {
				t.Fatal(err)
			}
		}
		if got := candidateTargets(t, e, "Property", "builder"); len(got) != 0 {
			t.Errorf("%s: linked to unrelated CI helper %v", stage, got)
		}
		if got := candidateTargets(t, e, "Property", ""); !maps.Equal(got, map[string]string{"Property": "local"}) {
			t.Errorf("%s: missing top-level call %v", stage, got)
		}
		var count, inScope int
		err := e.st.DB.QueryRow(`
SELECT count(*), count(DISTINCT CASE WHEN ed.start_byte >= n.local_start_byte
    AND ed.start_byte < n.local_end_byte THEN n.id END)
FROM edges ed JOIN edge_candidates ec ON ed.id=ec.edge_id
JOIN nodes n ON n.id=ec.dst_node_id WHERE ed.dst_name='Next'`).Scan(&count, &inScope)
		if err != nil || count != 2 || inScope != 2 {
			t.Errorf("%s: Next targets=%d, in scope=%d, error=%v", stage, count, inScope, err)
		}
	}
}

func TestStaticEditInvalidatesOtherFiles(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	const caller = "class App { void Call(dynamic x) { x.Read(); } }"
	if err := e.IndexFile(ctx, "/wt", "App.cs", []byte(caller), 1, int64(len(caller))); err != nil {
		t.Fatal(err)
	}
	for i, modifier := range []string{"", "static ", ""} {
		code := []byte("class Source { public " + modifier + "void Read() {} }")
		if err := e.ReindexFileIncremental(ctx, "/wt", "Source.cs", code, int64(i+1), int64(len(code))); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{}
		if modifier == "" {
			want["Source.Read"] = "name"
		}
		if got := candidateTargets(t, e, "Read", "x"); !maps.Equal(got, want) {
			t.Fatalf("modifier %q: candidates after edit = %v, want %v", modifier, got, want)
		}
		if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if got := candidateTargets(t, e, "Read", "x"); !maps.Equal(got, want) {
			t.Fatalf("modifier %q: candidates after full resolve = %v, want %v", modifier, got, want)
		}
	}
}

func TestResolveUpdatesOnlyChangedCallTargets(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	src := []byte("package demo\nfunc Call() { Same(); Missing() }\nfunc Same() {}")
	for _, wt := range []string{"/a", "/b"} {
		if err := e.IndexFile(ctx, wt, "demo.go", src, 1, int64(len(src))); err != nil {
			t.Fatal(err)
		}
		if err := e.Resolve(ctx, wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
	}
	// Simulate a stale target in both worktrees without deleting any nodes.
	// An unrelated or unchanged call must not be rewritten.
	if _, err := e.st.DB.Exec(`
UPDATE edges SET dst_node_id=src_node_id WHERE dst_name='Missing';
CREATE TRIGGER detect_unrelated_change BEFORE UPDATE OF dst_node_id ON edges
WHEN OLD.kind='calls' AND (OLD.dst_name='Same'
     OR (SELECT worktree FROM files WHERE id=OLD.file_id)='/b')
BEGIN SELECT RAISE(FAIL,'unnecessary write'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/a", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	for _, wt := range []string{"/a", "/b"} {
		var cleared bool
		err := e.st.DB.QueryRow(`SELECT dst_node_id IS NULL FROM edges e JOIN files f ON f.id=e.file_id
WHERE e.dst_name='Missing' AND f.worktree=?`, wt).Scan(&cleared)
		if err != nil || cleared != (wt == "/a") {
			t.Errorf("%s: stale target cleared=%t, err=%v", wt, cleared, err)
		}
	}
}

func TestBlockNamespacesDoNotLeak(t *testing.T) {
	for _, tc := range []struct{ path, src string }{
		{"n.cs", "namespace A { class One {} } namespace B { class Two {} } class Three {}"},
		{"n.ts", "namespace A { export class One {} } namespace B { export class Two {} } class Three {}"},
	} {
		e := newTestEngine(t)
		if err := e.IndexFile(t.Context(), "/wt", tc.path, []byte(tc.src), 1, int64(len(tc.src))); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]string{"One": "A.One", "Two": "B.Two", "Three": "Three"} {
			var got string
			if err := e.st.DB.QueryRow("SELECT qualified_name FROM nodes WHERE name=?", name).Scan(&got); err != nil || got != want {
				t.Errorf("%s: %s = %q, want %q (error %v)", tc.path, name, got, want, err)
			}
		}
	}
}

func TestFullResolveReevaluatesBases(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	index := func(path, code string) {
		t.Helper()
		if err := e.IndexFile(ctx, "/wt", path, []byte(code), 1, int64(len(code))); err != nil {
			t.Fatal(err)
		}
	}
	index("other/Base.cs", "namespace Other; class Base {}")
	index("app/Child.cs", "namespace App; class Child : Base {}")
	for _, want := range []string{"Other.Base", "App.Base"} {
		if want == "App.Base" {
			index("app/Base.cs", "namespace App; class Base {}")
		}
		if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
			t.Fatal(err)
		}
		var got string
		err := e.st.DB.QueryRow(`SELECT n.qualified_name FROM edges ed JOIN nodes n ON n.id=ed.dst_node_id WHERE ed.kind='extends'`).Scan(&got)
		if err != nil || got != want {
			t.Fatalf("base = %q, want %q (error %v)", got, want, err)
		}
	}
}

// Namespace declarations repeat across C# files. An import may have a
// better representative in the same file or directory, or none at all.
func TestCSharpImportLocality(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	files := map[string]string{
		"a/first.cs":     "namespace Shared; class X {}",
		"b/second.cs":    "namespace Shared; class Y {}",
		"b/third.cs":     "namespace Shared; class Z {}",
		"b/self.cs":      "using Shared; namespace Shared; class App {}",
		"b/nearby.cs":    "using Shared; class UI {}",
		"c/other.cs":     "using Shared; class Remote {}",
		"c/alias.cs":     "using Alias = Shared.Y; class Another {}",
		"a/unrelated.cs": "using Unknown; class Unrelated { void Unknown() {} }",
	}
	for path, code := range files {
		if err := e.IndexFile(ctx, "/wt", path, []byte(code), 1, int64(len(code))); err != nil {
			t.Fatal(err)
		}
	}
	const other = "namespace Shared; class Y {}"
	if err := e.IndexFile(ctx, "/other", "a.cs", []byte(other), 1, int64(len(other))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check := func(stage, nearby, alias string) {
		t.Helper()
		for caller, want := range map[string]string{
			"b/self.cs": "b/self.cs", "b/nearby.cs": nearby, "c/other.cs": "a/first.cs",
			"c/alias.cs": alias, "a/unrelated.cs": "",
		} {
			var result string
			err := e.st.DB.QueryRow(`
SELECT coalesce(dst.path,'') FROM edges ed
  JOIN files src ON src.id=ed.file_id
  LEFT JOIN nodes node ON node.id=ed.dst_node_id
  LEFT JOIN files dst ON dst.id=node.file_id
 WHERE ed.kind='imports' AND src.path=? AND src.worktree='/wt'`, caller).Scan(&result)
			if err != nil || result != want {
				t.Errorf("%s: %s imports %q, want %q (err %v)", stage, caller, result, want, err)
			}
		}
	}
	check("initial", "b/second.cs", "b/second.cs")
	const replacement = "namespace New; class Other {}"
	if err := e.ReindexFileIncremental(ctx, "/wt", "b/second.cs", []byte(replacement), 2, int64(len(replacement))); err != nil {
		t.Fatal(err)
	}
	check("incremental", "b/self.cs", "")
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check("full", "b/self.cs", "")
}

// Rust has separate namespaces for types, values and macros. A spelling
// collision with a function, module or impl must not change these targets.
func TestRustReferenceTargets(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	code := []byte(`mod test {}
fn trace() {}
macro_rules! trace { () => {} }
fn echo() {}
struct Copy;
impl Item {}
struct Item;
mod user { use super::Item; }
#[proc_macro_attribute]
pub fn tagged(_: TokenStream, input: TokenStream) -> TokenStream { input }
#[proc_macro_derive(Persist)]
pub fn derive_persist(input: TokenStream) -> TokenStream { input }
#[derive(Copy, Persist)]
struct Data;
#[test]
#[tagged]
fn run() { trace!(); echo!(); }`)
	if err := e.IndexFile(ctx, "/wt", "lib.rs", code, 1, int64(len(code))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(ctx, "/wt", noopProgress{}); err != nil {
		t.Fatal(err)
	}
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			code = append([]byte("// moved\n"), code...)
			if err := e.ReindexFileIncremental(ctx, "/wt", "lib.rs", code, 2, int64(len(code))); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct{ kind, name, want string }{
			{"references", "trace", "macro"},
			{"references", "echo", ""},
			{"imports", "Item", "struct"},
			{"annotates", "test", ""},
			{"annotates", "Copy", ""},
			{"annotates", "Persist", "macro"},
			{"annotates", "tagged", "macro"},
		} {
			var got string
			err := e.st.DB.QueryRow(`
SELECT coalesce(n.kind,'') FROM edges ed LEFT JOIN nodes n ON n.id=ed.dst_node_id
 WHERE ed.kind=? AND ed.dst_name=?`, tc.kind, tc.name).Scan(&got)
			if err != nil || got != tc.want {
				t.Errorf("%s %s %s: got target kind %q, want %q (err %v)", stage, tc.kind, tc.name, got, tc.want, err)
			}
		}
	}
}
