package graph

import (
	"slices"
	"strings"
	"testing"
)

func TestPythonImportedReceivers(t *testing.T) {
	const providers = `class Session:
    def write(self): return 1

class Store(Session):
    def read(self): return 2

class Reader(Session): pass
`
	const caller = `from .cache import Store as Active, Reader

def save():
    current = Active()
    return current.read(), current.write()

def examine(current: Reader):
    return current.write()
`
	const unrelated = `class Store:
    def read(self): return 0
    def write(self): return 0

class Active(Store): pass

class Reader:
    def write(self): return 0

class Local(Reader):
    def write(self): return 0
`
	e, wt := indexedWorktree(t, map[string][]byte{
		"pkg/cache.py": []byte(providers), "pkg/client.py": []byte(caller),
		"pkg/other.py": []byte(unrelated),
	})
	check := func(parent string) {
		t.Helper()
		want := []string{
			"examine -> " + parent + ".write @pkg/cache.py (typed)",
			"save -> " + parent + ".write @pkg/cache.py (typed)",
			"save -> Store.read @pkg/cache.py (typed)",
			"save -> Store @pkg/cache.py (ctor)",
		}
		slices.Sort(want)
		if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
			t.Errorf("targets %v, want %v", got, want)
		}
	}
	check("Session")
	for _, name := range []string{"Transport", "Session"} {
		writeBumped(t, wt, "pkg/cache.py", strings.ReplaceAll(providers, "Session", name))
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		check(name)
	}
}

func TestPythonImportedTypeEdits(t *testing.T) {
	const caller = `from cache import Store as Active
def save():
    current = Active()
    return current.read(), current.missing()
`
	const store = `class Store:
    def read(self): return 1
`
	const other = `class Active:
    def read(self): return 0
    def missing(self): return 0

class Store:
    def read(self): return 0
    def missing(self): return 0
`
	e := newTestEngine(t)
	wt := t.TempDir()
	src := &mutMemSource{files: map[string]string{"app.py": caller, "other.py": other, "cache.py": store}}
	check := func(valid bool) {
		t.Helper()
		var want []string
		if valid {
			want = []string{"save -> Store @cache.py (ctor)", "save -> Store.read @cache.py (typed)"}
		}
		if err := e.Reconcile(t.Context(), wt, src); err != nil {
			t.Fatal(err)
		}
		if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
			t.Errorf("incremental: %v, want %v", got, want)
		}
		if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
			t.Errorf("full: %v, want %v", got, want)
		}
	}
	check(true)
	src.files["src/cache.py"] = "# competing empty module\n"
	check(false)
	delete(src.files, "src/cache.py")
	check(true)
	src.files["cache.py"] = store + "Store = other\n"
	check(false)
	src.files["cache.py"] = store
	check(true)
	delete(src.files, "cache.py")
	check(false)
}

func TestPythonImportedUnresolvedParent(t *testing.T) {
	// When a re-export leaves the parent ambiguous, an otherwise
	// possible inherited call can still be useful as an uncertain lead.
	e, wt := indexedWorktree(t, map[string][]byte{
		"app.py":          []byte("from tests import Fake\ndef run(x: Fake): return x.send()\n"),
		"tests.py":        []byte("from pkg import Service\nclass Fake(Service): pass\n"),
		"pkg/__init__.py": []byte("from .core import Service\n"),
		"pkg/Service.py":  []byte("# Potential submodule competes with the re-export.\n"),
		"unrelated.py":    []byte("class Service: pass\n"),
		"pkg/core.py":     []byte("class Service:\n    def send(self): pass\n"),
	})
	for range 2 {
		if got := pythonTargets(t, e, "calls"); !slices.Equal(got, []string{"run -> Service.send @pkg/core.py (name)"}) {
			t.Errorf("lost possible inherited target: %v", got)
		}
		writeBumped(t, wt, "app.py", "from tests import Fake\ndef run(x: Fake): return x.send()  # edited\n")
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPythonImportedTypeUpgrade(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"app.py":       []byte("from cache import Store as Active\ndef run():\n    client = Active()\n    return client.send()\n"),
		"cache.py":     []byte("class Store:\n    def send(self): return 42\n"),
		"other.py":     []byte("class Active:\n    def send(self): pass\n"),
		"unrelated.go": []byte("package misc\nfunc Start(){}"),
	})
	want := []string{"run -> Store @cache.py (ctor)", "run -> Store.send @cache.py (typed)"}
	if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
		t.Fatalf("clean targets %v", got)
	}
	if _, err := e.st.DB.Exec(`
 DELETE FROM module_types;
 DELETE FROM module_exports WHERE node_id IN (SELECT id FROM nodes WHERE kind='class');
 DELETE FROM edge_candidates WHERE edge_id IN (SELECT id FROM edges WHERE kind='calls');
 UPDATE edges SET dst_node_id=NULL WHERE kind='calls';
 UPDATE files SET reparse=3 WHERE language='python';
 CREATE TRIGGER keep_class BEFORE DELETE ON nodes
 WHEN old.kind='class' BEGIN SELECT RAISE(ABORT,'rewrote an existing class'); END;`); err != nil {
		t.Fatal(err)
	}
	writeBumped(t, wt, "unrelated.go", "package misc\nfunc Start(){ println(42) }")
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if got := pythonTargets(t, e, "calls"); !slices.Equal(got, want) {
		t.Errorf("upgraded targets %v, want %v", got, want)
	}
}
