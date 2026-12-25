package graph

import (
	"strings"
	"testing"
)

func TestCSharpOverloadsByArgumentCount(t *testing.T) {
	const use = `class Runner : Parent {
    void Send() {}
    void Send(int value) {}
    void Run(Box box, IPipe pipe, dynamic runtime) {
        this.Send(1);
        box.Save(2);
        Box.Read(4, 5);
        var next = new Box(1);
        base.Open(1,2);
        pipe.Copy(1,2);
        box.Tag("a");
        Extensions.Mark(box, 3);
        runtime.Build(1);
    }
}`
	const definitions = `class Box : Parent {
    static Box() {}
    public Box() {}
    public Box(int value) {}
    public void Save() {}
    public void Save(int n, bool report = true) {}
    public static void Read() {}
    public static void Read(params int[] batch) {}
    public void Build() {}
    public void Build(int x) {}
}
class Parent {
    public void Open() {}
    public void Open(int x,int y) {}
}
interface IPipe { void Copy(); void Copy(int x,int y); }
class Pipe : IPipe {
    public void Copy() {}
    public void Copy(int x,int y) {}
}
static class Extensions {
    public static void Tag(this Box b) {}
    public static void Tag(this Box b, string s) {}
    public static void Mark(this Box b) {}
    public static void Mark(this Box b, int n) {}
}`
	e, wt := indexedWorktree(t, map[string][]byte{"use.cs": []byte(use), "defs.cs": []byte(definitions)})
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			now := []byte(use + "\n")
			if err := e.ReindexFileIncremental(t.Context(), wt, "use.cs", now, 2, int64(len(now))); err != nil {
				t.Fatal(err)
			}
		}
		for name, expected := range map[string]string{
			"Send": "Send(int value)", "Save": "Save(int n", "Read": "Read(params", "Box": "Box(int value)",
			"Open": "Open(int x", "Copy": "Copy(int x", "Tag": "Tag(this Box b, string", "Mark": "Mark(this Box b, int", "Build": "Build(int x",
		} {
			var n int
			var sig string
			if err := e.st.DB.QueryRow(`
SELECT count(*), coalesce(group_concat(n.signature,'; '),'') FROM edges e
 JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes n ON n.id=ec.dst_node_id
 WHERE e.kind='calls' AND e.dst_name=?`, name).Scan(&n, &sig); err != nil {
				t.Fatal(err)
			}
			want := 1
			if name == "Copy" {
				want = 2
			} // the interface and its implementation
			if n != want || strings.Count(sig, expected) != want {
				t.Errorf("%s %s: %d candidates %q, want %d matching %q", stage, name, n, sig, want, expected)
			}
		}
	}
}

// A parameter edit can preserve a declaration ID, name and owner. Calls
// in files with untouched contents must gain and lose candidates anyway.
func TestCSharpOverloadSignatureEdit(t *testing.T) {
	const one = "class Service { public void Run(int x){} }"
	const two = "class Service { public void Run(int x,int y){} }"
	e, wt := indexedWorktree(t, map[string][]byte{
		"svc.cs": []byte(one),
		"use.cs": []byte("class App { void Main(Service s) { s.Run(1); } }"),
	})
	for i, src := range []string{two, one} {
		if err := e.ReindexFileIncremental(t.Context(), wt, "svc.cs", []byte(src), int64(i+2), int64(len(src))); err != nil {
			t.Fatal(err)
		}
		if got, want := resolvedCallEdges(t, e, wt), i; got != want {
			t.Errorf("after %s: got %d resolved, want %d", src, got, want)
		}
		before := resolveSignature(t, e, wt)
		if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if before != resolveSignature(t, e, wt) {
			t.Fatalf("incremental resolution differs for %q", src)
		}
	}
}

// The receiver's compile-time declaration provides optional defaults and
// parameter-array expansion. Implementations need only share its signature.
func TestCSharpInterfaceUsesDeclaredArguments(t *testing.T) {
	const use = `class Main { void Run(ISink s) { s.Put(); s.Write("a", "b"); } }`
	e, wt := indexedWorktree(t, map[string][]byte{
		"main.cs": []byte(use),
		"sink.cs": []byte(`interface ISink {
    void Put(int x=1);
    void Write(params string[] values);
}
class Sink : ISink {
    public void Put(int x) {}
    public void Put() {}
    public void Write(string[] values) {}
    public void Write(string a, string b) {}
}`),
	})
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			now := []byte(use + "\n")
			if err := e.ReindexFileIncremental(t.Context(), wt, "main.cs", now, 2, int64(len(now))); err != nil {
				t.Fatal(err)
			}
		}
		for name, expected := range map[string]string{"Put": "Put(int x)", "Write": "Write(string[] values)"} {
			var sig string
			if err := e.st.DB.QueryRow(`SELECT coalesce(group_concat(n.signature),'')
FROM edges e JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes n ON n.id=ec.dst_node_id
WHERE e.dst_name=? AND ec.method='iface'`, name).Scan(&sig); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(sig, ",") || !strings.Contains(sig, expected) {
				t.Errorf("%s %s got %q, want implementation with %s", stage, name, sig, expected)
			}
		}
	}
}

func TestCSharpPrimaryConstructorCandidates(t *testing.T) {
	files := map[string]string{
		"main.cs": `using Right; class Entry {
    void Run(){
        new Row(1);
        new Unit(42, true);
        new Point();
        new Pair();
        var zero = new Sample();
    }
}`,
		"other.cs": `namespace Left;
record Row(int a, int b);
class Unit(int a) {}
class Sample { static Sample() {} public Sample(int x) {} }`,
		"right.cs": `namespace Right;
record Row(int a);
class Unit(int a, bool b=false) {}
struct Point(int x,int y) {}
record struct Pair(int a, int b);
record Sample();`,
	}
	for _, name := range []string{"Row", "Unit", "Point", "Pair", "Sample"} {
		checkCallTarget(t, files, "main.cs", name, "right.cs")
	}
}

func TestCSharpInferredCreationFollowsReturnTypeEdits(t *testing.T) {
	const code = `class Factory {
    public async Task<Left.Item> Load() {
        await Ready();
        return new(42);
    }
}`
	e, wt := indexedWorktree(t, map[string][]byte{
		"factory.cs": []byte(code),
		"left.cs":    []byte("namespace Left; record Item(int id);"),
		"right.cs":   []byte("namespace Right; record Item(int id);"),
	})
	for i, want := range []string{"Left.Item", "Right.Item", ""} {
		if i > 0 {
			target := want
			if target == "" {
				target = "Missing.Item"
			}
			src := []byte(strings.Replace(code, "Left.Item", target, 1))
			if err := e.ReindexFileIncremental(t.Context(), wt, "factory.cs", src, int64(i+1), int64(len(src))); err != nil {
				t.Fatal(err)
			}
		}
		var got string
		var line int
		if err := e.st.DB.QueryRow(`SELECT coalesce(n.qualified_name,''),e.line
FROM edges e LEFT JOIN nodes n ON n.id=e.dst_node_id
WHERE e.dst_name='Item' AND e.syntax='new'`).Scan(&got, &line); err != nil {
			t.Fatal(err)
		}
		if line != 4 || got != want {
			t.Errorf("inferred creation %q at line %d, want %q at line 4", got, line, want)
		}
	}
}

func TestCSharpLocalPrimaryConstructorBeforeUnrelatedOverload(t *testing.T) {
	files := map[string]string{
		"main.cs": `namespace Main;
record Item(int Id);
class Factory {
    Item Make() => new(42);
    static Part Create() => new Part();
    record Part();
}`,
		"other.cs": `namespace Other;
class Item { public Item(int n) { } }
class Part { public Part() { } }`,
	}
	for _, name := range []string{"Item", "Part"} {
		checkCallTarget(t, files, "main.cs", name, "main.cs")
	}
	// A namesake in a separate namespace in the same file is out of scope.
	files["main.cs"] = `using Other;
namespace Different { record Item(int Id); }
namespace Main { class Factory { Item Make() => new(42); } }`
	checkCallTarget(t, files, "main.cs", "Item", "other.cs")
}
