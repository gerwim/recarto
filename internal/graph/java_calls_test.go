package graph

import (
	"strings"
	"testing"
)

func TestJavaOverloads(t *testing.T) {
	const defs = `class Tape extends Base {
    Tape() {}
    Tape(int n) {}
    void store() {}
    void store(int id, Object... data) {}
    static void send() {}
    static void send(int n) {}
 }
 class Base {
    void read() {}
    void read(int a, int b) {}
 }
 interface Emitter {
    void emit();
    void emit(String... names);
 }
 class Pipe implements Emitter {
    public void emit() {}
    public void emit(String[] names) {}
 }
 record Note(String key) { Note { } }`
	const use = `class Task {
    void start() {}
    void start(int n) {}
    void run(Tape tape, Emitter output) {
        this.start(1);
        tape.store(1, "A", "B");
        Tape.send(2);
        tape.read(1, 2);
        output.emit("x", "y");
        new Tape(1);
        new Note("key");
    }
 }`
	e, wt := indexedWorktree(t, map[string][]byte{"Defs.java": []byte(defs), "Task.java": []byte(use)})
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			now := []byte(use + "\n")
			if err := e.ReindexFileIncremental(t.Context(), wt, "Task.java", now, 2, int64(len(now))); err != nil {
				t.Fatal(err)
			}
		}
		for name, want := range map[string][]string{
			"start": {"start(int n)"}, "store": {"store(int id"}, "send": {"send(int n)"}, "read": {"read(int a"},
			"emit": {"emit(String... names)", "emit(String[] names)"}, "Tape": {"Tape(int n)"}, "Note": {"Note {"},
		} {
			var count int
			var sig string
			if err := e.st.DB.QueryRow(`SELECT count(*),coalesce(group_concat(n.signature,'; '),'') FROM edges e
            JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes n ON n.id=ec.dst_node_id
            WHERE e.kind='calls' AND e.dst_name=?`, name).Scan(&count, &sig); err != nil {
				t.Fatal(err)
			}
			if count != len(want) {
				t.Errorf("%s %s: %d candidates %q, want %d", stage, name, count, sig, len(want))
			}
			for _, w := range want {
				if !strings.Contains(sig, w) {
					t.Errorf("%s %s candidates %q missing %q", stage, name, sig, w)
				}
			}
		}
	}
}

func TestJavaNoMatchingConstructor(t *testing.T) {
	for _, decl := range []string{"class Box { Box(int n) {} }", "class Box {}", "record Box(int n) { Box { } }"} {
		checkCallTarget(t, map[string]string{"Main.java": "class Main { Object run() { return new Box(1, 2); }}", "Box.java": decl}, "Main.java", "Box", "")
	}
}

func TestJavaOverloadEditInOtherFile(t *testing.T) {
	const one = `class Encoder { void write(String key) {} }`
	const two = `class Encoder { void write(String key, int value) {} }`
	e, wt := indexedWorktree(t, map[string][]byte{"Encoder.java": []byte(one), "Use.java": []byte(`class Use { void run(Encoder e) { e.write("key"); } }`)})
	for i, src := range []string{one, two, one} {
		if err := e.ReindexFileIncremental(t.Context(), wt, "Encoder.java", []byte(src), int64(i+2), int64(len(src))); err != nil {
			t.Fatal(err)
		}
		if got, want := resolvedCallEdges(t, e, wt), 1-i%2; got != want {
			t.Errorf("%s: resolved %d calls, want %d", src, got, want)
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

func TestJavaReceiverScope(t *testing.T) {
	const java = `package demo;
 import service.Port;
 import service.Parent;
 import java.util.Map;
 import java.util.Objects;
 import java.util.function.Predicate;
 class Task<T extends Parent> extends Parent {
   void run(T input, Port port, Predicate<String> test, Map.Entry<?,?> item) {
       input.read();
       port.send();
       Port.open();
       new Port(1);
       super.send();
       test.test("x");
       item.getKey();
       Objects.requireNonNull(port);
   }
   <T extends Port> void run(T other) { other.send(); }
 }`
	const good = `package service;
 class Parent { void read() {} void send() {} }
 class Port { Port(int n) {} static void open() {} void send() {} }`
	const wrong = `package old;
 class Port { Port(int n) {} static void open() {} void send() {} }
 class Parent { void read() {} void send() {} }
 class Predicate { boolean test(String n) { return false; } }
 class Entry { int getKey(){ return 0; } }
 class Objects { static void requireNonNull(Object v) {} }`
	e, wt := indexedWorktree(t, map[string][]byte{"Task.java": []byte(java), "A.java": []byte(wrong), "Z.java": []byte(good)})
	check := func(stage string) {
		t.Helper()
		for _, tc := range []struct{ name, receiver, qn, kind string }{
			{"read", "input", "service.Parent.read", "typed"}, {"send", "port", "service.Port.send", "typed"},
			{"open", "service.Port", "service.Port.open", "static"}, {"Port", "service", "service.Port.Port", "name"},
			{"send", "super", "service.Parent.send", "typed"}, {"send", "other", "service.Port.send", "typed"},
		} {
			if got := candidateTargets(t, e, tc.name, tc.receiver); len(got) != 1 || got[tc.qn] != tc.kind {
				t.Errorf("%s %s.%s: got %v, want %s %s", stage, tc.receiver, tc.name, got, tc.qn, tc.kind)
			}
		}
		var count, linked int
		if err := e.st.DB.QueryRow(`SELECT count(*), count(dst_node_id) FROM edges WHERE kind='calls' AND dst_name IN ('getKey','test','requireNonNull')`).Scan(&count, &linked); err != nil {
			t.Fatal(err)
		}
		if count != 3 || linked != 0 {
			t.Errorf("%s: %d calls to external methods, %d wrongly linked", stage, count, linked)
		}
	}
	check("full")
	if err := e.ReindexFileIncremental(t.Context(), wt, "Task.java", []byte(java+"\n"), 2, int64(len(java)+1)); err != nil {
		t.Fatal(err)
	}
	check("incremental")
	// Losing an explicitly imported class cannot redirect a call to a
	// different package, even when the latter has the only remaining match.
	if err := e.ReindexFileIncremental(t.Context(), wt, "Z.java", []byte("package service;"), 3, 16); err != nil {
		t.Fatal(err)
	}
	if got := resolvedCallEdges(t, e, wt); got != 0 {
		t.Errorf("after removing service: got %d links", got)
	}
	if err := e.ReindexFileIncremental(t.Context(), wt, "Z.java", []byte(good), 4, int64(len(good))); err != nil {
		t.Fatal(err)
	}
	check("restored")
}

func TestJavaBaseEdit(t *testing.T) {
	const nested = `package p; class Outer { static class Inner extends BASE {} }`
	const use = `package p; class Task extends Outer.Inner {
     void work(Outer.Inner r){ super.run(); r.run(); this.run(); run(); }
 }`
	bases := func(base string) []byte { return []byte(strings.Replace(nested, "BASE", base, 1)) }
	e, wt := indexedWorktree(t, map[string][]byte{
		"Outer.java": bases("A"), "Task.java": []byte(use),
		"A.java": []byte("package p; class A { void run(){} }"),
		"B.java": []byte("package p; class B { void run(){} }"),
	})
	for i, base := range []string{"A", "B", "A"} {
		if i > 0 {
			buf := bases(base)
			if err := e.ReindexFileIncremental(t.Context(), wt, "Outer.java", buf, int64(i+1), int64(len(buf))); err != nil {
				t.Fatal(err)
			}
		}
		for _, recv := range []string{"super", "r", "this", ""} {
			if got := candidateTargets(t, e, "run", recv); len(got) != 1 || got["p."+base+".run"] != "typed" {
				t.Errorf("base %s: receiver %q got %v", base, recv, got)
			}
		}
		before := resolveSignature(t, e, wt)
		if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if before != resolveSignature(t, e, wt) {
			t.Fatalf("incremental resolution differs for %q", base)
		}
	}
}

func TestJavaAnonymousMethodDoesNotInheritOuterBase(t *testing.T) {
	checkCallTarget(t, map[string]string{
		"Task.java": `class Task extends Parent {
       static void emit(String value) {}
       Object open() { return new Object() { void run(){ emit("ok"); } }; }
    }`,
		"Parent.java": "class Parent { void emit(int value) {} }",
	}, "Task.java", "emit", "Task.java")
}
