package graph

import (
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/parse"
)

func TestJavaOverloadTypes(t *testing.T) {
	const service = `class Codec {
   void put(String key, boolean value) {}
   void put(String key, int value) {}
   static void order(int[] value) {}
   static void order(byte[] value) {}
   Codec(double number) {}
   Codec(long number) {}
   void send(String value) {}
   void send(char value) {}
   void read(String data) {}
   void read(Integer data) {}
 }`
	const task = `class Task {
   void call(Codec codec, byte[] input, Object other, int i) {
     codec.put("key", 8);
     Codec.order(input);
     new Codec(2L);
     codec.send('X');
     codec.read((Integer)other);
   }
 }`
	e, wt := indexedWorktree(t, map[string][]byte{"Codec.java": []byte(service), "Task.java": []byte(task)})
	check := func(stage string) {
		t.Helper()
		for name, want := range map[string]string{
			"put": "int value", "order": "byte[] value", "Codec": "long number", "send": "char value", "read": "Integer data",
		} {
			var sig string
			var candidates int
			if err := e.st.DB.QueryRow(`SELECT n.signature,(SELECT count(*) FROM edge_candidates ec WHERE ec.edge_id=ed.id)
          FROM edges ed JOIN nodes n ON ed.dst_node_id=n.id
          WHERE ed.kind='calls' AND ed.dst_name=?`, name).Scan(&sig, &candidates); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(sig, want) || candidates != 2 {
				t.Errorf("%s %s: %q, %d candidates, want %q among 2", stage, name, sig, candidates, want)
			}
		}
	}
	check("full")
	now := task + "\n"
	if err := e.ReindexFileIncremental(t.Context(), wt, "Task.java", []byte(now), 2, int64(len(now))); err != nil {
		t.Fatal(err)
	}
	check("caller edit")
	// Changing parameter types without changing the name, order or count
	// must still recompute the winner in a different file.
	swap := strings.NewReplacer("int value", "boolean value", "boolean value", "int value", "long number", "double number", "double number", "long number").Replace(service)
	if err := e.ReindexFileIncremental(t.Context(), wt, "Codec.java", []byte(swap), 3, int64(len(swap))); err != nil {
		t.Fatal(err)
	}
	check("overload edit")
	before := resolveSignature(t, e, wt)
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	if before != resolveSignature(t, e, wt) {
		t.Fatal("incremental resolution differs")
	}
}

// With the type of the second argument unknown, the first formal's
// exact match is insufficient. int can widen to long, and the second
// argument can make the exact match inapplicable.
func TestJavaOverloadUnknownDiscriminator(t *testing.T) {
	const src = `class Codec {
   void put(long key, int value) {}
   void put(int key, String value) {}
   int next() { return 1; }
   void run() { put(1, next()); }
 }`
	e, _ := indexedWorktree(t, map[string][]byte{"Codec.java": []byte(src)})
	var count, levels int
	if err := e.st.DB.QueryRow(`SELECT count(*),count(DISTINCT ec.confidence)
  FROM edges e JOIN edge_candidates ec ON ec.edge_id=e.id
 WHERE e.kind='calls' AND e.dst_name='put'`).Scan(&count, &levels); err != nil {
		t.Fatal(err)
	}
	if count != 2 || levels != 1 {
		t.Errorf("want two tied overloads, got %d at %d confidence levels", count, levels)
	}
}

func TestJavaOverloadSharedFormal(t *testing.T) {
	// Both overloads take Number. The exact spelling of the subtype of
	// Number does not affect the choice between the two second arguments.
	const src = `class Ledger {
   void put(Number n, boolean value) {}
   void put(Number n, int value) {}
   void run(Integer key) {
     int value=1;
     put(key,value);
   }
 }`
	e, wt := indexedWorktree(t, map[string][]byte{"Ledger.java": []byte(src)})
	var sig string
	if err := e.st.DB.QueryRow(`SELECT n.signature FROM edges ed JOIN nodes n ON ed.dst_node_id=n.id
 WHERE ed.kind='calls' AND ed.dst_name='put'`).Scan(&sig); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sig, "int value") {
		t.Errorf("used %s", sig)
	}
	now := strings.Replace(src, "put(key,value)", "put(other(),unknown())", 1)
	if err := e.ReindexFileIncremental(t.Context(), wt, "Ledger.java", []byte(now), 2, int64(len(now))); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := e.st.DB.QueryRow("SELECT count(*) FROM java_arguments").Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Errorf("%d stale argument hints after a call changed", count)
	}
}

func TestJavaOverloadOwner(t *testing.T) {
	// A bare spelling across different owners cannot identify a method
	// on an untyped receiver even when only one parameter matches.
	e, _ := indexedWorktree(t, map[string][]byte{
		"A.java":   []byte("class A { void send(boolean v) {} }"),
		"B.java":   []byte("class B { void send(int v) {} }"),
		"App.java": []byte("class App { void run(){ unknown().send(1); } }"),
	})
	var count, levels int
	if err := e.st.DB.QueryRow(`SELECT count(*),count(DISTINCT ec.confidence)
  FROM edges e JOIN edge_candidates ec ON ec.edge_id=e.id
 WHERE e.kind='calls' AND e.dst_name='send'`).Scan(&count, &levels); err != nil {
		t.Fatal(err)
	}
	if count != 2 || levels != 1 {
		t.Errorf("unrelated candidates: %d at %d confidence levels", count, levels)
	}
}

func TestJavaArrayOverloads(t *testing.T) {
	const service = `class Codec {
    void put(boolean[] data) {}
    void put(Object[] data) {}
    void add(boolean x) {}
    void add(int x) {}
    void use(String v) {}
    void use(String[] v) {}
    void count(char n) {}
    void count(int n) {}
 }`
	const task = `class Task {
    void call(Codec codec, String[][] tags, int[] xs) {
       codec.put(tags[0]);
       codec.add(xs[0]);
       codec.use(tags[0]);
       codec.count(xs.length);
    }
 }`
	e, wt := indexedWorktree(t, map[string][]byte{"Codec.java": []byte(service), "Task.java": []byte(task)})
	check := func(stage, put string) {
		t.Helper()
		for name, want := range map[string]string{
			"put": put, "add": "int x", "use": "String[] v", "count": "int n",
		} {
			var sig string
			var candidates, levels int
			if err := e.st.DB.QueryRow(`SELECT n.signature, count(*), count(DISTINCT ec.confidence)
 FROM edges ed JOIN nodes n ON ed.dst_node_id=n.id JOIN edge_candidates ec ON ec.edge_id=ed.id
 WHERE ed.kind='calls' AND ed.dst_name=? GROUP BY ed.id`, name).Scan(&sig, &candidates, &levels); err != nil {
				t.Fatal(err)
			}
			if candidates != 2 || (want == "" && levels != 1) || (want != "" && (levels != 2 || !strings.Contains(sig, want))) {
				t.Errorf("%s %s: %q, %d candidates at %d levels, want %q (empty means a tie)", stage, name, sig, candidates, levels, want)
			}
		}
	}
	check("full", "Object[] data")
	// Either reference type can take String[]. Don't keep the previous
	// preference when the formerly primitive alternative changes.
	edit := strings.Replace(service, "boolean[] data", "CharSequence[] data", 1)
	if err := e.ReindexFileIncremental(t.Context(), wt, "Codec.java", []byte(edit), 2, int64(len(edit))); err != nil {
		t.Fatal(err)
	}
	check("new reference type", "")
	edit = strings.Replace(task, "put(tags[0])", "put((CharSequence[])tags[0])", 1)
	if err := e.ReindexFileIncremental(t.Context(), wt, "Task.java", []byte(edit), 3, int64(len(edit))); err != nil {
		t.Fatal(err)
	}
	check("explicit cast", "CharSequence[] data")
	before := resolveSignature(t, e, wt)
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	if before != resolveSignature(t, e, wt) {
		t.Fatal("incremental resolution differs")
	}
}

func TestJavaArrayTies(t *testing.T) {
	method := func(name string, types ...string) overload {
		o := overload{target: name, file: "F.java", name: "F.put"}
		for _, typ := range types {
			o.params = append(o.params, parse.Parameter{Types: []parse.TypeName{{Name: typ}}, Overload: typ})
		}
		return o
	}
	objects := method("objects", "Object[]")
	integers := method("integers", "int[]")
	booleans := method("booleans", "boolean[]")
	fixed := []overload{integers, objects, booleans}
	for _, tt := range []struct {
		arg, want string
	}{
		{"String[]", "objects"}, {"Object[]", "objects"}, {"int[][]", "objects"},
		{"int[]", "integers"}, {"boolean[]", "booleans"}, {"byte[]", ""}, {"String", ""}, {"", ""},
	} {
		if got := matchOverload([]string{tt.arg}, fixed); got != tt.want {
			t.Errorf("%q matched %q, want %q", tt.arg, got, tt.want)
		}
	}
	other := integers
	other.name = "G.put"
	groupCS := []overload{integers, objects}
	for i := range groupCS {
		groupCS[i].csharp = true
	}
	for name, group := range map[string][]overload{
		"another reference": {objects, method("chars", "CharSequence[]")},
		"another array":     {objects, method("more", "int[][]")},
		"primitive scalar":  {objects, method("scalar", "byte")},
		"unknown":           {objects, method("unknown", "")},
		"omitted tail":      {objects, method("tail", "boolean[]", "String[]")},
		"other owner":       {objects, other},
		"C#":                groupCS,
	} {
		if got := matchOverload([]string{"String[]"}, group); got != "" {
			t.Errorf("%s: selected %s", name, got)
		}
	}
	pair := []overload{method("a", "Object[]", "int"), method("b", "int[]", "boolean")}
	if got := matchOverload([]string{"String[]", ""}, pair); got != "" {
		t.Errorf("unknown argument: selected %s", got)
	}
}
