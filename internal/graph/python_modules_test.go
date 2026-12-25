package graph

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// A class and its module often share a name, and may both provide a
// method named parse. A module import must not also offer the method.
func TestPythonModuleReceiverTrace(t *testing.T) {
	wt := t.TempDir()
	const parser = `class Reader:
    def parse(self):
        return "method"

def parse():
    return "function"
`
	writeBumped(t, wt, "lib/Reader.py", parser)
	writeBumped(t, wt, "lib/__init__.py", "")
	writeBumped(t, wt, "lib/run.py", "from . import Reader\n\ndef load():\n    return Reader.parse()\n")
	e := fromScratch(t, wt)
	check := func(conf string) {
		t.Helper()
		trace, err := e.TraceCallPath(t.Context(), wt, "load", "callees", 1, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(trace.Chains) != 1 || len(trace.Chains[0]) != 2 {
			t.Fatalf("expected one direct call, got %v", trace.Chains)
		}
		hop := trace.Chains[0][1]
		if hop.QualifiedName != "parse" || hop.Path != "lib/Reader.py" || hop.Line != 5 || hop.Resolution != "import" || hop.Confidence != conf {
			t.Fatalf("target %+v, want the module function at %s confidence", hop, conf)
		}
		callers, err := e.TraceCallPath(t.Context(), wt, "Reader.parse", "callers", 1, 0)
		if err != nil || len(callers.Chains) != 1 || len(callers.Chains[0]) != 1 || callers.Chains[0][0].QualifiedName != "Reader.parse" {
			t.Fatalf("unrelated method claims a caller: %v, %v", callers, err)
		}
	}
	check("high")
	writeBumped(t, wt, "lib/Reader.py", parser+"from native import *\n")
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check("low")
	if got := moduleLinks(t, e, wt); len(got) != 0 {
		t.Fatalf("promoted a possible wildcard replacement: %v", got)
	}
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	check("low")
}

func TestPythonModulePackageAndAliasEdits(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "src/pkg/__init__.py", "# package\n")
	writeBumped(t, wt, "src/pkg/converter.py", "def normalize(value):\n    return value.strip()\n")
	writeBumped(t, wt, "main.py", `from pkg import converter as util
from pkg.converter import normalize as clean
import pkg.converter as codec
def run(value):
    return util.normalize(clean(codec.normalize(value)))
`)
	writeBumped(t, wt, "other.py", "def normalize(): pass\ndef clean(): pass\n")
	writeBumped(t, wt, "pkg/converter.js", "export function normalize(){}")
	e := fromScratch(t, wt)
	const bare = "main.py:clean -> src/pkg/converter.py:normalize"
	const receiver = "main.py:normalize -> src/pkg/converter.py:normalize"
	for _, tc := range []struct {
		file, content string
		want          []string
	}{
		{"src/pkg/__init__.py", "# unchanged package\n", []string{bare, receiver, receiver}},
		{"src/pkg/__init__.py", "converter = service\n", []string{bare, receiver}},
		{"src/pkg/__init__.py", "from other import converter\n", []string{bare, receiver}},
		{"src/pkg/__init__.py", "def __getattr__(name): return service\n", []string{bare, receiver}},
		{"src/pkg/__init__.py", "from dynamic import *\n", []string{bare, receiver}},
		{"src/pkg/__init__.py", "converter =(\n", []string{bare, receiver}},
		{"src/pkg/__init__.py", "# simple\n", []string{bare, receiver, receiver}},
		{"pkg/converter.py", "def other(): pass\n", nil},
		{"pkg/converter.py", "", []string{bare, receiver, receiver}},
		{"src/pkg/converter.py", "def normalize(x): return x\nnormalize = service\n", nil},
		{"src/pkg/converter.py", "from compat import *\ndef normalize(x): return x\n", []string{bare, receiver, receiver}},
	} {
		if tc.content != "" {
			writeBumped(t, wt, tc.file, tc.content)
		} else if err := os.Remove(filepath.Join(wt, tc.file)); err != nil {
			t.Fatal(err)
		}
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		if got := moduleLinks(t, e, wt); !slices.Equal(got, tc.want) {
			t.Fatalf("%s = %q: links %v, want %v", tc.file, tc.content, got, tc.want)
		}
		actual := resolveSignature(t, e, wt)
		fresh := resolveSignature(t, fromScratch(t, wt), wt)
		if actual != fresh {
			t.Fatalf("after %s = %q: incremental\n%s\nfresh\n%s", tc.file, tc.content, actual, fresh)
		}
	}
}

// An old or interrupted index can have a matching file hash but no call
// to attach to. Rebuild the graph without reporting edits to user code.
func TestModuleBackfillRetriesIncompleteGraph(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "lib.py", "def normalize(value): return value.strip()\n")
	writeBumped(t, wt, "main.py", "import lib\ndef clean(x): return lib.normalize(x)\n")
	e := fromScratch(t, wt)
	want := resolveSignature(t, e, wt)
	if _, err := e.st.DB.Exec(`
 DELETE FROM edges WHERE dst_name='normalize' AND kind='calls';
 DELETE FROM module_paths;
 DELETE FROM module_exports;
 UPDATE files SET reparse=3;`); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if got := resolveSignature(t, e, wt); got != want {
		t.Fatalf("after recovering the call\n%s\nwant\n%s", got, want)
	}
	var edits int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM graph_deltas`).Scan(&edits); err != nil || edits != 0 {
		t.Errorf("unexpected edits %d, %v", edits, err)
	}
}
