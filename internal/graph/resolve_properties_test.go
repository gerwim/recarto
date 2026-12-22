package graph

import (
	"maps"
	"testing"
)

func TestCSharpMemberReceivers(t *testing.T) {
	const src = `using Cart=global::Commerce.Cart;
 class Checkout {
    private Cart _cart;
    void Run(Cart data, Record row, Field slot, Primary primary, IBox box) {
        data.Value.Commit();
        data!.Value.Commit();
        data.Value!.Commit();
        data.Value?.Commit();
        data?.Value.Commit();
        data?.Value?.Commit();
        (data.Value).Commit();
        this._cart.Value.Commit();
        row.Value.Commit();
        slot.Value.Commit();
        box.Value.Commit();
        primary.Value.Commit();
        data.Flags.Add(1);
    }
 }`
	const defs = `using Payment=global::Accounts.Entry;
namespace Commerce { public partial class Cart {
     public Payment Value {get; init;}
     public List<int> Flags = new();
} }
namespace Extra.Commerce { public class Cart { public Noise Value; } }
record Record(Payment Value);
interface IBox { Payment Value {get;} }
class Field { public Payment Value; }
class Primary(Payment Value) {}
class Noise {
    public void Commit() {}
    public void Add(int x) {}
}
namespace Accounts { public class Entry { public void Commit() {} } }
namespace Extra.Accounts { public class Entry { public void Commit() {} } }`
	e, wt := indexedWorktree(t, map[string][]byte{"use.cs": []byte(src), "api.cs": []byte(defs)})
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			reindexFile(t, e, wt, "use.cs")
		}
		for _, recv := range []string{"data.Value", "data!.Value", "data?.Value", "(data.Value)", "this._cart.Value", "row.Value", "slot.Value", "box.Value"} {
			got := candidateTargets(t, e, "Commit", recv)
			if !maps.Equal(got, map[string]string{"Accounts.Entry.Commit": "typed"}) {
				t.Errorf("%s %s.Commit(): %v", stage, recv, got)
			}
		}
		if got := candidateTargets(t, e, "Add", "data.Flags"); len(got) != 0 {
			t.Errorf("%s unrelated Add: %v", stage, got)
		}
		if got := candidateTargets(t, e, "Commit", "primary.Value"); got["Accounts.Entry.Commit"] == "typed" {
			t.Errorf("%s ordinary primary constructor parameter became a property", stage)
		}
	}
}

func TestCSharpMemberReceiverEdit(t *testing.T) {
	const call = `class Client { void Run(Envelope e){ e.Data.Commit(); } }`
	const left = `class Envelope { public Left Data {get;} }`
	const right = `class Envelope { public Right Data {get;} }`
	const field = `class Envelope { public Right Data; }`
	const base = `class Right : Base {}`
	e, wt := indexedWorktree(t, map[string][]byte{
		"use.cs": []byte(call), "type.cs": []byte(left), "right.cs": []byte(base),
		"api.cs": []byte("class Left { public void Commit(){} } class Base { public void Commit(){} }"),
	})
	for i, step := range []struct{ path, source, want string }{
		{"type.cs", left, "Left.Commit"},
		{"type.cs", right, "Base.Commit"},
		{"type.cs", field, "Base.Commit"},
		{"right.cs", "class Right {}", ""},
		{"right.cs", base, "Base.Commit"},
		{"type.cs", "class Envelope { public Left Data; }", "Left.Commit"},
		{"type.cs", "class Envelope { public Remote Data; }", ""},
	} {
		if err := e.ReindexFileIncremental(t.Context(), wt, step.path, []byte(step.source), int64(i+2), int64(len(step.source))); err != nil {
			t.Fatal(err)
		}
		got := candidateTargets(t, e, "Commit", "e.Data")
		if step.want == "" && len(got) != 0 || step.want != "" && (len(got) != 1 || got[step.want] != "typed") {
			t.Errorf("after %s targets %v, want %q", step.source, got, step.want)
		}
		before := resolveSignature(t, e, wt)
		if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if resolveSignature(t, e, wt) != before {
			t.Fatalf("incremental resolution differs for %s", step.source)
		}
	}
}

func TestCSharpMemberReceiverAmbiguity(t *testing.T) {
	const use = `class Client { void Run(Crate box) { box.Part.Save(); } }`
	const one = `namespace A; record Crate(Left Part); class Left { public void Save() {} }`
	const two = `namespace B; record Crate(Right Part); class Right { public void Save() {} }`
	e, wt := indexedWorktree(t, map[string][]byte{"use.cs": []byte(use), "one.cs": []byte(one)})
	// The other worktree has a matching type and property in another namespace.
	// It must not cast doubt on an unambiguous in-worktree result.
	if err := e.IndexFile(t.Context(), t.TempDir(), "two.cs", []byte(two), 1, int64(len(two))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check := func(want map[string]string) {
		t.Helper()
		if got := candidateTargets(t, e, "Save", "box.Part"); !maps.Equal(got, want) {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	check(map[string]string{"A.Left.Save": "typed"})
	// Both definitions are now visible. With no disambiguating namespace,
	// a name match is still possible but has no reliable type.
	if err := e.ReindexFileIncremental(t.Context(), wt, "two.cs", []byte(two), 2, int64(len(two))); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{"A.Left.Save": "name", "B.Right.Save": "name"})
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check(map[string]string{"A.Left.Save": "name", "B.Right.Save": "name"})
}
