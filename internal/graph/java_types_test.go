package graph

import (
	"strings"
	"testing"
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
