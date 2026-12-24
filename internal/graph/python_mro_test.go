package graph

import (
	"slices"
	"strings"
	"testing"
)

func TestPythonMultipleInheritanceOrder(t *testing.T) {
	const bases = `class Parent:
    def render(self): return "parent"

class First(Parent):
    def save(self): return "first"

class Second:
    def save(self): return "second"
    def render(self): return "second"
`
	const child = `from bases import First, Second

class View(First, Second):
    def display(self):
        return self.render(), super().save()
`
	const leaf = `from child import View

class Result(View):
    def output(self):
        return self.save(), super().render()
`
	e, wt := indexedWorktree(t, map[string][]byte{
		"bases.py": []byte(bases), "child.py": []byte(child), "leaf.py": []byte(leaf),
	})
	check := func(save, render string) {
		t.Helper()
		var want []string
		for _, caller := range []string{"View.display", "Result.output"} {
			for _, target := range []string{save + ".save", render + ".render"} {
				want = append(want, caller+" -> "+target+" @bases.py (typed)")
			}
		}
		slices.Sort(want)
		if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
			t.Errorf("calls %v, want %v", got, want)
		}
	}
	check("First", "Parent")
	for i, src := range []string{strings.Replace(child, "View(First, Second)", "View(Second, First)", 1), child} {
		writeBumped(t, wt, "child.py", src)
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			check("Second", "Second")
		} else {
			check("First", "Parent")
		}
	}
	// A method-only edit leaves the inheritance graph intact.
	src := strings.Replace(bases, "def render", "def other", 1)
	writeBumped(t, wt, "bases.py", src)
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check("First", "Second")
	writeBumped(t, wt, "bases.py", bases)
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check("First", "Parent")
}

func TestPythonMultipleInheritanceDiamond(t *testing.T) {
	const src = `class Parent:
    def render(self): return "base"

class Left(Parent): pass

class Right(Parent):
    def render(self): return "right"

class Both(Left, Right):
    def output(self): return self.render()
`
	e, _ := indexedWorktree(t, map[string][]byte{"app.py": []byte(src)})
	want := []string{"Both.output -> Right.render @app.py (typed)"}
	if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
		t.Fatalf("shared base must follow both children: %v", got)
	}
}

func TestPythonOrderFallback(t *testing.T) {
	bases := pythonBases{
		"Common": nil, "X": nil, "Y": nil,
		"Child": {"Left", "Right"}, "Left": {"Common"}, "Right": {"Common"},
		"Leaf": {"Child"}, "External": {"", "Right"},
		"Cycle": {"Loop", "Left"}, "Loop": {"Cycle"},
		"XY": {"X", "Y"}, "YX": {"Y", "X"}, "Conflict": {"XY", "YX"},
		"Duplicate": {"X", "X"},
	}
	if got := bases.order("Leaf"); !slices.Equal(got, []string{"Leaf", "Child", "Left", "Right", "Common"}) {
		t.Errorf("leaf order %v", got)
	}
	for _, name := range []string{"Left", "External", "Cycle", "Conflict", "Duplicate"} {
		if got := bases.order(name); got != nil {
			t.Errorf("%s unexpectedly overrides the default ordering: %v", name, got)
		}
	}
}

func TestPythonOrderUpgradeWithEdit(t *testing.T) {
	const bases = `class Left:
    def render(self): return "left"

class Right:
    def render(self): return "right"
    def unique(self): return 42

class View(Left, Right): pass
`
	const consumer = `from bases import View

class Child(View):
    def display(self): return self.render(), self.unique()
`
	e, wt := indexedWorktree(t, map[string][]byte{
		"bases.py": []byte(bases), "consumer.py": []byte(consumer),
		"edit.go": []byte("package misc\nfunc Start(){}"),
	})
	expected := pythonTargets(t, e, "calls")
	if !slices.Equal(expected, []string{
		"Child.display -> Left.render @bases.py (typed)",
		"Child.display -> Right.unique @bases.py (typed)",
	}) {
		t.Fatalf("unexpected clean links %v", expected)
	}
	// A v63 store can have both parents and select the second.
	// An unrelated edit at the same time must not hide this refresh.
	if _, err := e.st.DB.Exec(`
INSERT INTO edge_candidates(edge_id,dst_node_id,method,confidence)
 SELECT e.id,n.id,'typed',0.9 FROM edges e CROSS JOIN nodes n
  WHERE e.kind='calls' AND e.dst_name='render' AND n.qualified_name='Right.render';
UPDATE edges SET dst_node_id=(SELECT id FROM nodes WHERE qualified_name='Right.render')
 WHERE kind='calls' AND dst_name='render';
UPDATE files SET reparse=10 WHERE path='bases.py';
CREATE TRIGGER keep_base BEFORE DELETE ON nodes
 WHEN old.qualified_name='View' BEGIN SELECT RAISE(ABORT,'rewrote an existing class'); END;
CREATE TRIGGER keep_candidate BEFORE DELETE ON edge_candidates
 WHEN old.dst_node_id=(SELECT id FROM nodes WHERE qualified_name='Right.unique')
 BEGIN SELECT RAISE(ABORT,'rewrote an unrelated call'); END;`); err != nil {
		t.Fatal(err)
	}
	writeBumped(t, wt, "edit.go", "package misc\nfunc Stop(){}")
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if got := pythonTargets(t, e, "calls"); !slices.Equal(got, expected) {
		t.Errorf("upgraded links %v, want %v", got, expected)
	}
	var count int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM files WHERE reparse<>0`).Scan(&count); err != nil || count != 0 {
		t.Errorf("remaining refreshes %d, err %v", count, err)
	}
}

func TestPythonOrderKeepsPossibleTargetsWhenBasesAreIncomplete(t *testing.T) {
	for _, bases := range []string{"Unavailable, A, B", "factory(), A, B", "A, B, metaclass=Custom", "*unknown, A, B"} {
		source := `class A:
    def write(self): pass

class B:
    def write(self): pass

class View(` + bases + `):
    def save(self): self.write()
`
		e, _ := indexedWorktree(t, map[string][]byte{"app.py": []byte(source)})
		links := pythonTargets(t, e, "calls")
		for _, owner := range []string{"A", "B"} {
			if !slices.Contains(links, "View.save -> "+owner+".write @app.py (typed)") {
				t.Errorf("bases %q wrongly narrowed an incomplete hierarchy: %v", bases, links)
			}
		}
	}
}

func TestPythonOrderDynamicEdit(t *testing.T) {
	const known = `class Left:
    def read(self): return 1

class Right:
    def read(self): return 2

class Base(Left, Right): pass
`
	const consumer = `from bases import Base

class Child(Base):
    def report(self): return self.read()
`
	e, wt := indexedWorktree(t, map[string][]byte{"bases.py": []byte(known), "client.py": []byte(consumer)})
	for i, src := range []string{strings.Replace(known, "Left, Right", "Left, *extra, Right", 1), known} {
		writeBumped(t, wt, "bases.py", src)
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		want := []string{"Child.report -> Left.read @bases.py (typed)"}
		if i == 0 {
			want = append(want, "Child.report -> Right.read @bases.py (typed)")
		}
		if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
			t.Errorf("edit %d: calls %v, want %v", i, got, want)
		}
	}
}
