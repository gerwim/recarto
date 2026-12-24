package parse

import (
	"slices"
	"testing"
)

func TestPythonModuleScopes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const src = `from .jobs import attempt as run
from .. import helper as h
import pkg.lib as lib
def start():
    run()
    h.work()
    lib.finish()
    instance.lib.finish()
def param(run):
    run()
def assign():
    run()
    run = alias
class Tool:
    def attempt(self):
        pass
def attempt():
    pass
@decorate
def wrapped():
    pass
`
	got, err := r.ParseFile("python", "pkg/worker/tasks.py", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"pkg.worker.jobs.attempt", "pkg.helper.work", "pkg.lib.finish"}
	var names []string
	for _, c := range got.Imported {
		if c.ThroughPackage != (c.Name == "work") {
			t.Fatalf("package lookup: %+v", c)
		}
		if got.Edges[c.Edge].Line > 7 {
			t.Fatalf("wrong site %+v", got.Edges[c.Edge])
		}
		names = append(names, c.Module+"."+c.Name)
	}
	if !slices.Equal(names, want) {
		t.Errorf("bindings %v, want %v", names, want)
	}
	var exported []string
	for _, x := range got.Exports {
		if s := got.Symbols[x.Symbol]; (s.Kind != "function" && s.Kind != "class") || s.Name != x.Name {
			t.Fatalf("non-callable export %v", s)
		}
		exported = append(exported, x.Name)
	}
	if !slices.Equal(exported, []string{"start", "param", "assign", "Tool", "attempt"}) {
		t.Errorf("exports %v", exported)
	}
}

func TestPythonModuleShadowing(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, s := range []string{
		"def f(run=other): run()",
		"def f(run: Work): run()",
		"def f(*run: Work): run()",
		"def f(run: Work = other): run()",
		"def f(**run): run()",
		"f = lambda run: run()",
		"def f():\n    if loaded: run = alias\n    run()",
		"run, count = select()\nrun()",
		"run += fn\nrun()",
		"for x, run in jobs: run()",
		"[run() for run in jobs]",
		"with job() as run: run()",
		"try: start()\nexcept ValueError as run: run()",
		"if run := job(): run()",
		"del run\nrun()",
		"match obj:\n    case [run]: run()",
		"match obj:\n    case {'data': run}: run()",
		"def f():\n    global run\n    run = other\nrun()",
		"def run(): pass\nrun()",
		"from other import *\nrun()",
		"from other import run\nrun()",
	} {
		got, err := r.ParseFile("python", "pkg/jobs.py", []byte("from .core import run\n"+s+"\n"))
		if err != nil || len(got.Imported) > 0 {
			t.Errorf("shadowed %q: imports %v, %v", s, got.Imported, err)
		}
	}
}

func TestPythonModuleRequiresUnconditionalImports(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, src := range []string{
		"if prod:\n    from target import invoke\ninvoke()\n",
		"def f():\n    from target import invoke\n    invoke()\n",
		"from ...target import invoke\ninvoke()\n",
		"from target import invoke\ntry broken\n",
		"def invoke(): pass\ninvoke = alias\n",
		"def invoke(): pass\ndef invoke(): pass\n",
	} {
		got, err := r.ParseFile("python", "pkg/__init__.py", []byte(src))
		if err != nil || len(got.Imported) != 0 {
			t.Errorf("%q: %v %v", src, got.Imported, err)
		}
		for _, x := range got.Exports {
			if x.Name == "invoke" {
				t.Errorf("%q: exported rebound function", src)
			}
		}
	}
}

func TestPythonTypeImports(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const direct = "from .cache import Session as Client\n"
	const call = "def run():\n    client = Client()\n    return client.send()\n"
	for _, tt := range []struct {
		src string
		ok  bool
	}{
		{direct + call, true},
		{direct + "def apply(c: Client): return c.send()\n" + call, true},
		{call + direct, false},
		{direct + "def run(Client):\n    client = Client()\n", false},
		{direct + "def f():\n    client = other.Client()\n" + call, false},
		{direct + "def f(c: other.Client): return c.send()\n" + call, false},
		{direct + "Client = other.Session\n" + call, false},
		{direct + "from other import *\n" + call, false},
		{"if ready:\n    " + direct + call, false},
		{direct + "class Client: pass\n" + call, false},
		{direct + "from other import Client\n" + call, false},
	} {
		got, err := r.ParseFile("python", "pkg/main.py", []byte(tt.src))
		if err != nil {
			t.Fatal(err)
		}
		var want []ImportedType
		if tt.ok {
			want = []ImportedType{{Local: "Client", Module: "pkg.cache", Name: "Session"}}
		}
		if !slices.Equal(got.ImportedTypes, want) {
			t.Errorf("%q: types %v, want %v", tt.src, got.ImportedTypes, want)
		}
	}
}

func TestPythonModuleLocalClass(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const src = `from lib import Session

def run():
    return Session()

def local():
    class Session: pass
    return Session()
`
	got, err := r.ParseFile("python", "app.py", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Imported) != 1 || got.Imported[0].Name != "Session" || got.Edges[got.Imported[0].Edge].Line != 4 {
		t.Errorf("wrong class import: %+v", got.Imported)
	}
}

func TestPythonImportedReceiverBody(t *testing.T) {
	parse := pythonParser(t)
	var hashes []string
	for _, body := range []string{"item.read()", "item.read()  # current value", "item.write()"} {
		result := parse("from store import Item\ndef run():\n    item = Item()\n    return " + body + "\n")
		if len(result.Symbols) != 1 || len(result.ImportedTypes) != 1 || result.ImportedTypes[0].Name != "Item" {
			t.Fatalf("missing method or type: %+v", result)
		}
		hashes = append(hashes, result.Symbols[0].BodyHash)
	}
	if hashes[0] != hashes[1] || hashes[1] == hashes[2] {
		t.Errorf("comment and call hashes %v", hashes)
	}
}
