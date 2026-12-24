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
		if s := got.Symbols[x.Symbol]; s.Kind != "function" || s.Name != x.Name {
			t.Fatalf("non-function export %v", s)
		}
		exported = append(exported, x.Name)
	}
	if !slices.Equal(exported, []string{"start", "param", "assign", "attempt"}) {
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
