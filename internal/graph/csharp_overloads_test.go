package graph

import (
	"maps"
	"strings"
	"testing"
)

func TestCSharpOverloads(t *testing.T) {
	const service = `namespace Codec;
public class Writer {
    public void WriteValue(int value) { }
    public void WriteValue(int? value) { }
    public void WriteValue(string? value) { }
    public void Print(object value) { }
    public void Print(string? value) { }
    public void Send(string key, short value) { }
    public void Send(string key, bool value) { }
    public void Cast(float value) { }
    public void Cast(decimal value) { }
    public static void Order(long[] value) { }
    public static void Order(byte[]? value) { }
    public static void Number(uint value) { }
    public static void Number(long value) { }
}`
	const caller = `namespace Codec;
class Client {
    void Run(Writer w, int? number, byte[] input, object boxed) {
        w.WriteValue(number);
        w.Print("line");
        w.Send(Key(), true);
        w.Cast((decimal)boxed);
        Writer.Order(input);
        Writer.Number(42L);
    }
    string Key() => "";
}`
	e, wt := indexedWorktree(t, map[string][]byte{"Writer.cs": []byte(service), "Client.cs": []byte(caller)})
	check := func(stage, number string) {
		t.Helper()
		for name, want := range map[string]string{
			"WriteValue": number, "Print": "string?", "Send": "bool", "Cast": "decimal", "Order": "byte[]?", "Number": "long",
		} {
			var sig string
			var count, rivals int
			if err := e.st.DB.QueryRow(`SELECT n.signature, count(*), sum(ec.confidence=0.6)
 FROM edges e JOIN nodes n ON n.id=e.dst_node_id JOIN edge_candidates ec ON ec.edge_id=e.id
 WHERE e.kind='calls' AND e.dst_name=? GROUP BY e.id`, name).Scan(&sig, &count, &rivals); err != nil {
				t.Fatalf("%s %s: %v", stage, name, err)
			}
			if !strings.Contains(sig, want+" value") || count < 2 || rivals != count-1 {
				t.Errorf("%s %s: %q, %d of %d lower, want %s and all rivals retained", stage, name, sig, rivals, count, want)
			}
		}
	}
	check("clean", "int?")
	edit := func(path, src string, when int64) {
		t.Helper()
		if err := e.ReindexFileIncremental(t.Context(), wt, path, []byte(src), when, int64(len(src))); err != nil {
			t.Fatal(err)
		}
	}
	edit("Client.cs", strings.Replace(caller, "int? number", "int number", 1), 2)
	check("caller edit", "int")
	// Swapping two formal types changes neither names nor arities.
	swap := strings.NewReplacer("(int value", "(int? value", "(int? value", "(int value").Replace(service)
	edit("Writer.cs", swap, 3)
	check("target edit", "int")
	before := resolveSignature(t, e, wt)
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	if before != resolveSignature(t, e, wt) {
		t.Fatal("incremental resolution differs")
	}
}

func TestCSharpOverloadsStayTied(t *testing.T) {
	const source = `class Codec {
    void Put(long key, int value) { }
    void Put(int key, string value) { }
    void Flag(int flag, bool verbose) { }
    void Flag(bool flag, int verbose) { }
    void Expand(int count, params int[] values) { }
    void Expand(long count, int value) { }
    void Optional(int n, int other = 1) { }
    void Optional(long n) { }
    void Take(int number) { }
    void Take(ref int number) { }
    void Receive(int number) { }
    void Receive(in int number) { }
    void Convert(int number) { }
    void Convert<T>(T number) { }
    void Unknown(string name, bool enabled) { }
    void Unknown(object name, int count) { }
    void Choose(int n) { }
    void Choose<T>(T n) { }
    int Next() => 1;
    void Run(int x) {
        Put(1, Next());
        Flag(verbose: false, flag: 2);
        Expand(1, 2);
        Optional(1);
        Take(ref x);
        Receive(x);
        Convert(x);
        Unknown(Next().ToString(), true);
        Choose<int>(1);
    }
}`
	e, _ := indexedWorktree(t, map[string][]byte{"Codec.cs": []byte(source)})
	for _, name := range []string{"Put", "Flag", "Expand", "Optional", "Take", "Receive", "Convert", "Unknown", "Choose"} {
		var count, levels int
		if err := e.st.DB.QueryRow(`SELECT count(*),count(DISTINCT ec.confidence)
 FROM edges e JOIN edge_candidates ec ON ec.edge_id=e.id
 WHERE e.kind='calls' AND e.dst_name=?`, name).Scan(&count, &levels); err != nil {
			t.Fatal(err)
		}
		if count != 2 || levels != 1 {
			t.Errorf("%s has %d targets at %d confidence levels, want two tied overloads", name, count, levels)
		}
	}
}

func TestCSharpOverloadResultTracksEdits(t *testing.T) {
	const use = `class Sender {
    void Send(string label) {
        var packet = Factory.Make(label);
        packet.Seal();
    }
}`
	const types = `class Count { public void Seal() {} }
class Text { public void Seal() {} }
class Factory {
    public static Count Make(int n) => new();
    public static Text Make(string s) => new();
}`
	e, wt := indexedWorktree(t, map[string][]byte{"send.cs": []byte(use), "types.cs": []byte(types)})
	check := func(stage, target string) {
		t.Helper()
		want := map[string]string{"Text.Seal": "name", "Count.Seal": "name"}
		if target != "" {
			want = map[string]string{target + ".Seal": "typed"}
		}
		if got := candidateTargets(t, e, "Seal", "packet"); !maps.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", stage, got, want)
		}
	}
	check("clean", "Text")
	swap := strings.NewReplacer("int n", "string s", "string s", "int n").Replace(types)
	for i, step := range []struct{ file, source, target string }{
		{"types.cs", swap, "Count"},
		{"send.cs", strings.Replace(use, "Make(label)", "Make(label.Trim())", 1), ""},
		{"send.cs", use, "Count"},
		{"types.cs", types, "Text"},
	} {
		if err := e.ReindexFileIncremental(t.Context(), wt, step.file, []byte(step.source), int64(i+2), int64(len(step.source))); err != nil {
			t.Fatal(err)
		}
		check(step.file, step.target)
	}
}

func TestCSharpOverloadsNamedTypesAreLocal(t *testing.T) {
	const service = `namespace Codec;
class Packet {}
partial class Service {
    void Emit(object value) { }
    void Emit(Packet value) { }
    void Run(Packet packet) { Emit(packet); }
    void Generic<Packet>(Packet other) { Emit(other); }
    void Construct() { Emit(new Packet()); }
}`
	const other = `namespace Codec;
partial class Service {
    void Elsewhere(Packet field) { Emit(field); }
}`
	e, wt := indexedWorktree(t, map[string][]byte{"service.cs": []byte(service), "other.cs": []byte(other)})
	for _, stage := range []string{"clean", "reindexed"} {
		if stage == "reindexed" {
			reindexFile(t, e, wt, "service.cs")
		}
		for name, local := range map[string]bool{"Run": true, "Construct": true, "Generic": false, "Elsewhere": false} {
			var sig string
			var levels int
			if err := e.st.DB.QueryRow(`SELECT n.signature,COUNT(DISTINCT ec.confidence)
  FROM edges e JOIN nodes x ON x.id=e.src_node_id JOIN nodes n ON n.id=e.dst_node_id
  JOIN edge_candidates ec ON ec.edge_id=e.id
 WHERE x.name=? AND e.kind='calls' AND e.dst_name='Emit' GROUP BY e.id`, name).Scan(&sig, &levels); err != nil {
				t.Fatal(err)
			}
			if local && (levels != 2 || !strings.Contains(sig, "Packet value")) || !local && levels != 1 {
				t.Errorf("%s %s: signature %q at %d levels, local=%v", stage, name, sig, levels, local)
			}
		}
	}
}

// An explicit implementation can be called through its interface. A
// plain call to the same spelling inside the implementation must look
// for an ordinary member, even if its parameter type is less specific.
func TestCSharpExplicitInterfaceOverload(t *testing.T) {
	const service = `class Item { }
interface Sink { void Post(Item value); }
class Box : Sink {
    void Sink.Post(Item value) { Post(value); }
    public void Post(object value) { }
}
class Reader {
    void Run(Box box, Sink sink, Item item) {
        box.Post(item);
        sink.Post(item);
    }
}`
	e, wt := indexedWorktree(t, map[string][]byte{"service.cs": []byte(service)})
	for _, stage := range []string{"clean", "reindexed"} {
		if stage == "reindexed" {
			reindexFile(t, e, wt, "service.cs")
		}
		for _, recv := range []string{"", "box", "sink"} {
			var sig string
			var explicit int
			if err := e.st.DB.QueryRow(`SELECT n.signature, SUM(c.signature LIKE '%Sink.Post%')
 FROM edges e JOIN nodes n ON n.id=e.dst_node_id
 JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes c ON c.id=ec.dst_node_id
 WHERE e.kind='calls' AND e.dst_recv=? AND e.dst_name='Post' GROUP BY e.id`, recv).Scan(&sig, &explicit); err != nil {
				t.Fatal(err)
			}
			if recv == "sink" {
				if !strings.Contains(sig, "Post(Item") || explicit != 1 {
					t.Errorf("%s interface target %q with %d explicit implementations", stage, sig, explicit)
				}
			} else if !strings.Contains(sig, "Post(object") || explicit != 0 {
				t.Errorf("%s direct %q.Post target %q with %d explicit implementations", stage, recv, sig, explicit)
			}
		}
	}
}

func TestCSharpExplicitContractsRemainSeparate(t *testing.T) {
	const service = `using First = global::A.IRoute;
namespace A { public interface IRoute { void Send(int n); } }
namespace B { public interface IRoute { void Send(int n); } }
class Router : First, B.IRoute {
    void First.Send(int n) { }
    void B.IRoute.Send(int n) { }
}`
	const caller = `class Sender {
    void Run(A.IRoute a, B.IRoute b) {
        a.Send(1);
        b.Send(2);
    }
}`
	e, wt := indexedWorktree(t, map[string][]byte{"service.cs": []byte(service), "caller.cs": []byte(caller)})
	for _, stage := range []string{"clean", "caller.cs", "service.cs"} {
		if stage != "clean" {
			reindexFile(t, e, wt, stage)
		}
		for recv, target := range map[string]string{"a": "First.Send", "b": "B.IRoute.Send"} {
			var sig string
			var count int
			if err := e.st.DB.QueryRow(`SELECT count(*),coalesce(max(n.signature),'')
 FROM edges e JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes n ON n.id=ec.dst_node_id
 WHERE e.kind='calls' AND e.dst_recv=? AND e.dst_name='Send' AND ec.method='iface'`, recv).Scan(&count, &sig); err != nil {
				t.Fatal(err)
			}
			if count != 1 || !strings.Contains(sig, target) {
				t.Errorf("%s %s.Send: expected only %s, got %d implementations including %q", stage, recv, target, count, sig)
			}
		}
	}
}
