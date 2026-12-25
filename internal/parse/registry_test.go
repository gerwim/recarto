package parse

import (
	"strings"
	"sync"
	"testing"

	"github.com/gerwim/recarto/internal/parse/grammar"
)

func TestLangForExt(t *testing.T) {
	cases := map[string]string{
		"test.erl": "erlang", "test.hrl": "erlang", "sample.escript": "erlang",
		"schema.graphql": "graphql", "op.gql": "graphql", "api.graphqls": "graphql",
		"main.tf": "hcl", "vars.tfvars": "hcl", "config.hcl": "hcl",
		"main.ml": "ocaml", "events.proto": "proto",
		"a/b/main.go": "go", "x.cs": "csharp", "x.ts": "typescript",
		"x.tsx": "tsx", "x.js": "javascript", "x.jsx": "javascript",
		"x.mjs": "javascript", "x.cjs": "javascript", "src/lib.rs": "rust",
		"pkg/mod.py": "python", "a.pyw": "python", "a.mts": "typescript", "b.cts": "typescript",
		"src/Foo.java": "java", "util.c": "c", "math.h": "c", "runner.C": "cpp", "test.cc": "cpp", "test.HPP": "cpp", "code.cpp": "cpp", "a.csx": "csharp",
		"app.php": "php", "view.phtml": "php", "bin/setup.rb": "ruby", "ruby/Gemfile": "ruby", "Rakefile": "ruby", "a.rake": "ruby",
		"entry.sh": "bash", "lib.bash": "bash", ".bashrc": "bash", "App.kt": "kotlin", "build.gradle.kts": "kotlin", "a.lua": "lua",
		"main.zig": "zig", "Main.scala": "scala", "app.ex": "elixir", "mix.exs": "elixir", "app.dart": "dart", "tools.hs": "haskell",
		"app.jl": "julia", "main.R": "r", "migration.sql": "sql",
		"app.swift": "swift", "Counter.m": "objc", "app.fs": "fsharp", "demo.fsx": "fsharp",
		"run.ps1": "powershell", "Module.psm1": "powershell", "Page.vue": "vue", "View.svelte": "svelte",
	}
	for path, want := range cases {
		got, ok := LangForExt(path)
		if !ok || got != want {
			t.Errorf("LangForExt(%q) = %q,%v; want %q,true", path, got, ok, want)
		}
	}
	if _, ok := LangForExt("README.md"); ok {
		t.Error("LangForExt(.md) should be unsupported")
	}
}

func TestEveryPublishedFilePatternIsRecognized(t *testing.T) {
	for _, lang := range grammar.IDs() {
		patterns := grammar.FilePatterns(lang)
		if len(patterns) == 0 {
			t.Errorf("%s has no filename patterns", lang)
		}
		for _, pattern := range patterns {
			path := "dir/" + pattern
			if strings.HasPrefix(pattern, ".") {
				path = "dir/source" + pattern
			}
			if got, ok := LangForExt(path); !ok || got != lang {
				t.Errorf("published pattern %q selects %q, want %q", pattern, got, lang)
			}
		}
	}
}

func TestRegistryConcurrentCloseAndParse(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var wg sync.WaitGroup
	start := make(chan struct{})
	for _, file := range []struct{ lang, code string }{
		{"vue", "<script lang=\"ts\">function count(): number { return 1 }</script>"},
		{"svelte", "<script>function count() { return 2 }</script>"},
		{"rust", "pub fn count() -> i32 { 3 }"},
		{"rust", "fn count() {}"},
	} {
		wg.Go(func() {
			<-start
			for range 10 {
				res, err := r.ParseFile(file.lang, "", []byte(file.code))
				if err != nil || len(res.Symbols) != 1 || res.Symbols[0].Name != "count" {
					t.Errorf("parse %s during close: %+v, %v", file.lang, res, err)
					return
				}
			}
		})
	}
	close(start)
	for range 4 {
		r.Close()
	}
	wg.Wait()
}

func TestNewRegistryCompilesAllQueries(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, lang := range grammar.IDs() {
		t.Run(lang, func(t *testing.T) {
			if _, err := r.ParseFile(lang, "", nil); err != nil {
				t.Error(err)
			}
		})
	}
}
