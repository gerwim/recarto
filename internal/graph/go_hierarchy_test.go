package graph

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestGoHierarchyQuestions(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"go.mod": []byte("module example.org/demo\n"),
		"core/writer.go": []byte(`package core
 type Message string
 type Writer interface{ Write(Message) error }
 type Closer interface{ Close() }
 type Sink interface{ Writer; Closer }`),
		"impl/a.go": []byte(`package impl
 type Active struct{}
 type Passive int
 type Wrong struct{}
 func (Wrong) Write(string) error`),
		"impl/b.go": []byte(`package impl
 import shared "example.org/demo/core"
 func (*Active) Write(m shared.Message) error
 func (Active) Close()
 func (Passive) Write(shared.Message) error`),
		"other/b.go": []byte(`package other
 type Writer interface { Other() }
 type Extra struct{}
 func (Extra) Other()`),
		"impl/ignored_test.go": []byte(`package impl
 func (Passive) Close()`),
	})
	ctx := t.Context()
	hits, err := e.Implementations(ctx, wt, "core.Writer", "", 8)
	if err != nil || len(hits) != 2 || hits[0].Name != "Active" || hits[1].Name != "Passive" {
		t.Fatalf("core.Writer hits: %+v, %v", hits, err)
	}
	if hits[0].Match != "pointer_methods" || hits[1].Match != "methods" {
		t.Fatalf("receiver evidence: %+v", hits)
	}
	if s, _, err := e.LookupSnippet(ctx, wt, "", hits[0].Ref()); err != nil || !strings.Contains(s.Snippet, "Active struct") {
		t.Fatalf("snippet: %+v %v", s, err)
	}
	if up, err := e.Implementations(ctx, wt, hits[0].Ref(), "up", 8); err != nil || len(up) != 3 || up[0].Name != "Closer" || up[1].Name != "Sink" || up[2].Name != "Writer" {
		t.Fatalf("interfaces: %+v, %v", up, err)
	}
	for _, tc := range []struct{ q, kind, lang, want, match string }{
		{"Which structs implement core.Writer?", "", "", "Active", "pointer_methods"},
		{"Which types implement Writer in other/b.go?", "", "go", "Extra", "methods"},
		{"Which interfaces does Passive implement?", "", "", "Writer", "methods"},
		{"What implements core.Writer?", "type", "go", "Active", "pointer_methods"},
		{"What implements Sink?", "", "go", "Active", "pointer_methods"},
		{"Which classes implement Writer?", "", "", "", ""},
		{"Which types extend Writer?", "", "", "", ""},
		{"Which interfaces does Wrong implement?", "", "", "", ""},
		{"What implements core.Writer?", "", "rust", "", ""},
		{"What implements Remote.Writer?", "", "", "", ""},
	} {
		got, err := e.Search(ctx, wt, tc.q, tc.kind, tc.lang, 1)
		if err != nil || tc.want == "" && len(got) != 0 || tc.want != "" && (len(got) != 1 || got[0].Name != tc.want || got[0].Relation != "implements" || got[0].Match != tc.match || !got[0].DirectMatch()) {
			t.Errorf("%s: %+v, %v", tc.q, got, err)
		}
	}
}

func TestGoHierarchyInvalidation(t *testing.T) {
	const file = "worker.go"
	const method = "package job\nfunc (Worker) Run(int){}"
	e, wt := indexedWorktree(t, map[string][]byte{
		"worker.go": []byte(method),
		"types.go":  []byte("package job\ntype Job interface{ Run(int) }\ntype Worker struct{}"),
	})
	ctx := t.Context()
	check := func(want int) {
		t.Helper()
		rows, err := e.Implementations(ctx, wt, "Job", "", 10)
		if err != nil || len(rows) != want {
			t.Fatalf("Job: got %+v %v, want %d", rows, err, want)
		}
	}
	change := func(text string) {
		t.Helper()
		writeFile(t, wt, file, text)
		if err := e.ReindexFileIncremental(ctx, wt, file, []byte(text), 2, int64(len(text))); err != nil {
			t.Fatal(err)
		}
	}
	check(1)
	change("package job\nfunc (Worker) Run(string){}")
	check(0)
	change(method)
	check(1)
	if err := os.Remove(filepath.Join(wt, file)); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check(0)
}

func TestGoHierarchyRejectsUnindexedBytes(t *testing.T) {
	src := "package job\ntype Job interface{ Run() }\ntype Worker struct{}\nfunc (Worker) Run(){ }"
	e, wt := indexedWorktree(t, map[string][]byte{"worker.go": []byte(src)})
	// An edit that preserves length must still fail the content hash check.
	writeFile(t, wt, "worker.go", strings.Replace(src, "Run(){ }", "Run(){\t}", 1))
	for attempt := 0; attempt < 2; attempt++ {
		rows, err := e.Implementations(t.Context(), wt, "Job", "", 10)
		if err != nil || len(rows) != attempt {
			t.Fatalf("attempt %d: %+v %v", attempt, rows, err)
		}
		writeFile(t, wt, "worker.go", src)
	}
}

func TestGoHierarchyConcurrent(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{"w.go": []byte("package w\ntype I interface{ Run() }\ntype Worker int\nfunc (Worker) Run()")})
	var group sync.WaitGroup
	for range 8 {
		group.Go(func() {
			rows, err := e.Implementations(t.Context(), wt, "I", "", 1)
			if err != nil || len(rows) != 1 || rows[0].Name != "Worker" {
				t.Errorf("concurrent: %+v, %v", rows, err)
			}
		})
	}
	group.Wait()
}
