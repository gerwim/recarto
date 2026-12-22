package graph

import (
	"maps"
	"testing"
)

func TestCSharpFactoryReceivers(t *testing.T) {
	const src = `class Client {
   async Task Run(Api api) {
        api.Load().Save();
        var once=api.Load();
        once.Save();
        once.Open().Send();
        var second=once.Open();
        second.Send();
        var item=await api.LoadAsync();
        item.Save();
        var later=await api.LoadAsync().ConfigureAwait(false);
        later.Save();
        (await api.LoadAsync()).Save();
        Api.Build().Save();
        var box=api.Box();
        box.Data.Save();
        var bag=api.Values();
        bag.Add(1);
        Hand Local() => new();
        Local().Send();
        api.Send(new());
        once.Add(new());
    }
}`
	const api = `using Item=global::A.Info;
public class Api {
    public Item Load() => new();
    public ValueTask<Item> LoadAsync() => new();
    public static Item Build() => new();
    public List<int> Values() => new();
    public Box Box() => new();
    public void Send(Item i) {}
}
public class Hand{public void Send(){}}
public record Box(Item Data);
namespace A {public class Info{
    public Hand Open() => new();
    public void Save(){}
    public void Add(Hand entry){}
}}
namespace Other.A {public class Info{
    public void Save(){}
    public void Send(){}
    public void Add(object x){}
}}`
	e, wt := indexedWorktree(t, map[string][]byte{"api.cs": []byte(api), "use.cs": []byte(src)})
	for _, step := range []string{"full", "incremental"} {
		if step == "incremental" {
			reindexFile(t, e, wt, "use.cs")
		}
		for _, recv := range []string{"api.Load()", "once", "item", "later", "(await api.LoadAsync())", "Api.Build()", "box.Data"} {
			if got := candidateTargets(t, e, "Save", recv); !maps.Equal(got, map[string]string{"A.Info.Save": "typed"}) {
				t.Errorf("%s %s.Save() targets %v", step, recv, got)
			}
		}
		for _, recv := range []string{"once.Open()", "second", "Local()"} {
			if got := candidateTargets(t, e, "Send", recv); !maps.Equal(got, map[string]string{"Hand.Send": "typed"}) {
				t.Errorf("%s %s.Send() targets %v", step, recv, got)
			}
		}
		if got := candidateTargets(t, e, "Add", "bag"); len(got) != 0 {
			t.Errorf("%s unrelated Add: %v", step, got)
		}
		argumentTargets(t, e, wt, "A.Info", "Hand")
	}
}

func TestCSharpFactoryResultEdit(t *testing.T) {
	const use = `class Client {
    void Run(){
        var x = Api.Create();
        var writer = x.Open();
        writer.Save();
    }
}`
	const types = `class Left { public First Open()=>new(); }
class Right { public Second Open()=>new(); }
class First { public void Save() {} }
class Second { public void Save() {} }`
	const left = `class Api { public static Left Create()=>new(); }`
	const right = `class Api { public static Right Create()=>new(); }`
	const clash = `class Api {
    public static Left Create(int i=1)=>new();
    public static Right Create(string s="")=>new();
}`
	e, wt := indexedWorktree(t, map[string][]byte{"call.cs": []byte(use), "api.cs": []byte(left), "types.cs": []byte(types)})
	for i, step := range []struct{ source, want string }{
		{left, "First.Save"}, {right, "Second.Save"}, {clash, ""}, {"class Api {}", ""}, {left, "First.Save"},
	} {
		if err := e.ReindexFileIncremental(t.Context(), wt, "api.cs", []byte(step.source), int64(i+2), int64(len(step.source))); err != nil {
			t.Fatal(err)
		}
		want := map[string]string{"First.Save": "name", "Second.Save": "name"}
		if step.want != "" {
			want = map[string]string{step.want: "typed"}
		}
		if got := candidateTargets(t, e, "Save", "writer"); !maps.Equal(got, want) {
			t.Errorf("after %q, got %v, want %v", step.source, got, want)
		}
		before := resolveSignature(t, e, wt)
		if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if resolveSignature(t, e, wt) != before {
			t.Fatalf("incremental resolution differs for %q", step.source)
		}
	}
}

func TestCSharpResultScope(t *testing.T) {
	const code = `class First { public void Send(){} }
class Second { public void Send(){} }
class Client {
    First Get() => new();
    void Run(){
        var x = Get();
        void Inner(Second x){ x.Send(); }
        x.Send();
    }
}`
	e, wt := indexedWorktree(t, map[string][]byte{"scope.cs": []byte(code)})
	for _, step := range []string{"full", "incremental"} {
		if step == "incremental" {
			reindexFile(t, e, wt, "scope.cs")
		}
		want := map[string]string{"First.Send": "typed", "Second.Send": "typed"}
		if got := candidateTargets(t, e, "Send", "x"); !maps.Equal(got, want) {
			t.Errorf("%s targets %v, want %v", step, got, want)
		}
	}
}

func TestCSharpBoundedResultChains(t *testing.T) {
	const code = `class Link {
    public Link Next() => this;
    public void Done(){}
}
class Unrelated { public void Done(){} }
class Client {
    Link Get() => new();
    void Run(){
        Get().Next().Next().Next().Done();
        Get().Next().Next().Next().Next().Done();
    }
}`
	e, wt := indexedWorktree(t, map[string][]byte{"chain.cs": []byte(code)})
	for _, step := range []string{"full", "incremental"} {
		if step == "incremental" {
			reindexFile(t, e, wt, "chain.cs")
		}
		if got := candidateTargets(t, e, "Done", "Get().Next().Next().Next()"); !maps.Equal(got, map[string]string{"Link.Done": "typed"}) {
			t.Errorf("%s chain at limit got %v", step, got)
		}
		if got := candidateTargets(t, e, "Done", "Get().Next().Next().Next().Next()"); got["Link.Done"] == "typed" {
			t.Errorf("%s chain past limit got %v", step, got)
		}
	}
}
