package parse

import (
	"slices"
	"testing"
)

func TestCSharpImportsAndScopedAliases(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	source := `global using System;
using static System.Console;
using Alias = Outer.Box;
namespace Left {
    using Alias = global::Inner.Box<int>;
    class C : Alias {
        void Work(Alias value) {
            var next = new Alias();
            Alias.Check();
        }
    }
}
namespace Right {
    class D : Alias {
        void Run(Alias value) { Alias.Check(); }
    }
}`
	res, err := r.ParseFile("csharp", "aliases.cs", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	var edges, bindings []string
	for _, e := range res.Edges {
		target := e.DstName
		if e.Recv != "" {
			target = e.Recv + "." + target
		}
		edges = append(edges, e.Kind+" "+target)
	}
	for _, b := range res.Bindings {
		bindings = append(bindings, b.Name+" "+b.TypeName)
	}
	want := []string{"imports System", "imports System.Console", "imports Outer.Box", "imports Inner.Box",
		"extends Inner.Box", "calls Inner.Box", "calls Inner.Box.Check", "extends Outer.Box", "calls Outer.Box.Check"}
	if !slices.Equal(edges, want) {
		t.Errorf("edges %v, want %v", edges, want)
	}
	want = []string{"value Inner.Box", "next Inner.Box", "value Outer.Box"}
	if !slices.Equal(bindings, want) {
		t.Errorf("bindings %v, want %v", bindings, want)
	}
}

func TestCSharpExternAliases(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const code = `extern alias Api;
using Item = Api::Services.Message;
using F = Models;
using Api::Services;
using Services = Local;
namespace One {
    extern alias Old;
    class Runner : Api::Services.Base {
        void Test(Item item, Old::Bucket.Bridge bridge, F::Data data) {
            Api::Services.Helper.Read();
            var job = new Api :: Services.Job();
            var value = new Item();
            Api.Read();
        }
    }
}
namespace Two {
    class Runner : Old::Bucket.Base { }
}`
	res, err := r.ParseFile("csharp", "extern.cs", []byte(code))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, edge := range res.Edges {
		name := edge.DstName
		if edge.Recv != "" {
			name = edge.Recv + "." + name
		}
		names = append(names, edge.Kind+" "+name)
	}
	if want := []string{"imports Services.Message", "imports Models", "imports Services", "imports Local", "extends Services.Base", "calls Services.Helper.Read", "calls Services.Job", "calls Services.Message", "calls Api.Read", "extends Old.Bucket.Base"}; !slices.Equal(names, want) {
		t.Errorf("references %v, want %v", names, want)
	}
	bindings := make(map[string]string)
	for _, b := range res.Bindings {
		bindings[b.Name] = b.TypeName
	}
	if _, ok := bindings["Old"]; ok {
		t.Error("extern alias recorded as a field")
	}
	for name, typ := range map[string]string{"value": "Services.Message", "job": "Services.Job", "item": "Services.Message", "bridge": "Bucket.Bridge", "data": "Models.Data"} {
		if bindings[name] != typ {
			t.Errorf("%s has binding %q, want %q", name, bindings[name], typ)
		}
	}
}

func TestCSharpArgumentsAndParameters(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("csharp", "overloads.cs", []byte(`
record Row(int Index, int Count = 5);
class Work {
  public Work() { }
  void Print<T>(in int a, out T b, int c=0) { b=default; }
  void Build(int id, [System.Runtime.InteropServices.Optional] string name) {}
  void Gather(params int[] sizes) { }
  void Run(){
    void Calc(int p, int q) {}
    Calc(0, /* skip */ 1);
    Print<int>(0, out var i, c: 2);
    Build(id: 5);
    Gather();
    new Work {};
    Row record = new(/* comment */ 2);
    var next = new Row(4, 9);
  }
}
static class Extras {
  public static void Push(this Work w, string text="", params int[] labels) { }
}`))
	if err != nil {
		t.Fatal(err)
	}
	type shape struct {
		required, count int
		variadic        bool
	}
	want := map[string]shape{
		"Row": {1, 2, false}, "Work": {}, "Run": {}, "Print": {2, 3, false}, "Build": {1, 2, false},
		"Gather": {0, 1, true}, "Calc": {2, 2, false}, "Push": {1, 3, true},
	}
	for _, s := range res.Symbols {
		if s.Kind == "class" {
			continue
		}
		if p, ok := want[s.Name]; ok {
			if s.Parameters == nil || (shape{s.Parameters.Required, len(s.Parameters.Items), s.Parameters.Variadic}) != p {
				t.Errorf("%s parameters %v, want %v", s.Name, s.Parameters, p)
			}
			delete(want, s.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing declarations: %v", want)
	}
	var counts []int
	for _, e := range res.Edges {
		if e.Kind == "calls" {
			counts = append(counts, e.ArgCount)
		}
	}
	if want := []int{2, 3, 1, 0, 0, 1, 2}; !slices.Equal(counts, want) {
		t.Errorf("argument counts %v, want %v", counts, want)
	}
}

func TestCSharpGenericCreationCounts(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("csharp", "collections.cs", []byte(`
class App {
    void Run() {
        var pairs = new List<(string name, int count)>(size);
        var values = new List<(K key, V value)> { (x, y) };
        Save(pairs, map: new Dictionary<K,V> { [x] = Convert(y, z) });
        Write(values, a: new Dictionary<K,List<V>> { [x] = [y] }, b: new Dictionary<K,V> { [a] = b });
        Choose(1, empty ? new Map<K,V>() : new Map<K,V> { [a] = b }, 3);
        Check(new Amount() < low, high > 5);
    }
}`))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]int{}
	for _, e := range res.Edges {
		if e.Kind == "calls" {
			got[e.DstName] = append(got[e.DstName], e.ArgCount)
		}
	}
	for name, expected := range map[string][]int{"List": {1, 0}, "Save": {2}, "Convert": {2}, "Dictionary": {0, 0, 0}, "Write": {3}, "Check": {2}, "Amount": {0}, "Map": {0, 0}, "Choose": {3}} {
		if !slices.Equal(got[name], expected) {
			t.Errorf("%s counts %v, want %v", name, got[name], expected)
		}
	}
}

func TestCSharpPrivateMethods(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("csharp", "access.cs", []byte(`
class Worker {
    [Visible] void Default() {}
    private static void Hide() {}
    public void Open() {}
    protected void Reach() {}
    private protected void Derived() {}
    internal void Assembly() {}
}
struct Point { void Move() {} }
record Job { void Run() {} }
interface IWidget { void Do(); private void Inner() {} }
`))
	if err != nil {
		t.Fatal(err)
	}
	var private []string
	var methods int
	for _, s := range res.Symbols {
		if s.Kind == "method" {
			methods++
		}
		if s.Private {
			private = append(private, s.Name)
		}
	}
	if methods != 10 || !slices.Equal(private, []string{"Default", "Hide", "Move", "Run", "Inner"}) {
		t.Fatalf("found %d methods, private %v", methods, private)
	}
}

func TestCSharpInferredLocalTypes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("csharp", "provider.cs", []byte(`
using Provider=global::System.IServiceProvider;
class Example {
    void Use(Provider p, object value, Other custom) {
       var first=p.GetRequiredService<global::Api.Store>();
       var second = (p.GetKeyedService<Store>(1)!)!;
       var third = ((Api.Store)value);
       var fourth = value as Api.Store;
       var fifth = new Api.Store();
       var noProvider = custom.GetService<Store>();
       var wrongArity = p.GetService<Store>(1);
       var noKey = p.GetKeyedService<Store>();
       var many = p.GetRequiredService<A,B>();
       var noType = p.GetService(typeof(Store));
       var nested = Wrap(p.GetService<Store>());
       var different = p.GetServices<Store>();
       var computed = p.GetService<Store>()?.GetData();
    }
    void Separate(Other p) {var other=p.GetRequiredService<Store>();}
}`))
	if err != nil {
		t.Fatal(err)
	}
	var locals []string
	for _, b := range res.Bindings {
		if b.ScopeEnd == 0 {
			continue
		}
		name := b.TypeName
		if b.Rooted {
			name = "global::" + name
		}
		locals = append(locals, b.Name+" "+name)
	}
	want := []string{"first global::Api.Store", "second Store", "third Api.Store", "fourth Api.Store", "fifth Api.Store", "p.GetService<Store>() Store"}
	if !slices.Equal(locals, want) {
		t.Fatalf("inferred %v, want %v", locals, want)
	}
}

func TestCSharpResultTypes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("csharp", "api.cs", []byte(`
class Api<T> {
    T Open() => default;
    U Load<U>() => default;
    Task<T> Read() => default;
    ValueTask<U> Wait<U>() => default;
    dynamic Unknown() => null;
    global::Core.Result? Concrete() => new();
    void Work(){
        V Local<V>() => default;
    }
}`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]TypeName{
		"Open": {}, "Load": {}, "Unknown": {}, "Local": {},
		"Read": {Name: "Task"}, "Wait": {Name: "ValueTask"},
		"Concrete": {Name: "Core.Result", Rooted: true},
	}
	for _, sym := range res.Symbols {
		if typ, ok := want[sym.Name]; ok {
			if sym.ResultType != typ || sym.AwaitedType != (TypeName{}) {
				t.Errorf("%s returned %+v, awaited %+v", sym.Name, sym.ResultType, sym.AwaitedType)
			}
			delete(want, sym.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing declarations %v", want)
	}
}
