package graph

import (
	"fmt"
	"strings"
	"testing"
)

func TestNameSearchBreaksTiesAcrossTheWholePageBoundary(t *testing.T) {
	e := newTestEngine(t)
	// Identical documents get the same rank. Insert the best paths last
	// with enough rows to require trimming more than once.
	for i := 40; i >= 0; i-- {
		indexGo(t, e, fmt.Sprintf("lib%02d/run.go", i), "package p\nfunc StartWorker() {}\n")
	}
	for _, table := range []string{"nodes_fts", "nodes_fts_stem", "nodes_fts_tri"} {
		t.Run(table, func(t *testing.T) {
			got, err := e.ftsPass(t.Context(), table, `"worker"`, "/wt", "function", "go", 5)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 5 {
				t.Fatalf("got %d results", len(got))
			}
			for i, r := range got {
				if want := fmt.Sprintf("lib%02d/run.go", i); r.Path != want || r.Score != got[0].Score {
					t.Fatalf("result %d: %s (%g), want %s (%g)", i, r.Path, r.Score, want, got[0].Score)
				}
			}
		})
	}
}

func TestLanguageSearchStaysInsideWorktree(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "one.go", "package p\nfunc StartWorker() {}\n")
	b := []byte("fn start_worker() {}")
	if err := e.IndexFile(t.Context(), "/other", "two.rs", b, 1, int64(len(b))); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		root, lang string
		want       bool
	}{
		{"/wt", "go", true},
		{"/wt", "rust", false},
		{"/other", "go", false},
		{"/other", "rust", true},
	} {
		ok, err := e.hasLanguage(t.Context(), tt.root, tt.lang)
		if err != nil || ok != tt.want {
			t.Errorf("%s %s: got %t, %v, want %t", tt.root, tt.lang, ok, err, tt.want)
		}
		for _, query := range []string{"worker", "start worker"} {
			hits, err := e.SearchGuided(t.Context(), tt.root, query, []string{"StartWorker"}, "", tt.lang, 5)
			if err != nil || (len(hits) > 0) != tt.want {
				t.Errorf("%s %s %q: got %v, %v", tt.root, tt.lang, query, hits, err)
			}
		}
	}
}

func BenchmarkNamePass(b *testing.B) {
	e := newTestEngine(b)
	var src strings.Builder
	src.WriteString("package p\n")
	for i := range 1024 {
		fmt.Fprintf(&src, "func Start%sWorker%04d() {}\n", strings.Repeat("Long", i%32), i)
	}
	if err := e.IndexFile(b.Context(), "/wt", "worker.go", []byte(src.String()), 1, int64(src.Len())); err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		hits, err := e.ftsPass(b.Context(), "nodes_fts", `"worker"`, "/wt", "", "", 18)
		if err != nil || len(hits) != 18 {
			b.Fatalf("got %d hits, %v", len(hits), err)
		}
	}
}
