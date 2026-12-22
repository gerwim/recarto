package parse

import (
	"strings"
	"testing"
)

func TestMultilineCallsPointToCallee(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, tc := range []struct{ lang, path, source string }{
		{"csharp", "Runner.cs", "class Runner { void Run(Client client) { client\n .Flush<int>(); } }"},
		{"csharp", "Runner.cs", "class Runner { void Run(Client client) { client?\n .Flush(); } }"},
		{"go", "runner.go", "package x\nfunc Run(c *Client) { c.\n Flush() }"},
		{"python", "runner.py", "def run(c):\n return (c\n   .Flush())"},
		{"java", "Runner.java", "class Runner { void run(Client c) { c\n .Flush(); } }"},
		{"rust", "lib.rs", "fn run(c: Client) { c\n  .Flush::<usize>(); }"},
		{"typescript", "run.ts", "async function run(c: Client){ await c\n ?.Flush(); }"},
		{"javascript", "worker.js", "function run(c) { c\n  .Flush(); }"},
		{"csharp", "Runner.cs", "class Runner { void Run() { var c = new Tools.\n Flush<int>(); } }"},
		{"java", "Runner.java", "class Runner { void run() { new tools.\n Flush<Job>(); } }"},
		{"dart", "job.dart", "void run(Client c) { c.\n  Flush(); }"},
		{"swift", "job.swift", "func run(c: Client) { c\n  .Flush() }"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			got, err := r.ParseFile(tc.lang, tc.path, []byte(tc.source))
			if err != nil {
				t.Fatal(err)
			}
			offset := strings.Index(tc.source, "Flush")
			line := 1 + strings.Count(tc.source[:offset], "\n")
			count := 0
			for _, e := range got.Edges {
				if e.Kind != "calls" || e.DstName != "Flush" {
					continue
				}
				count++
				if int(e.Line) != line || int(e.StartByte) != offset {
					t.Errorf("got line %d byte %d, want line %d byte %d", e.Line, e.StartByte, line, offset)
				}
			}
			if count != 1 {
				t.Errorf("want one call to Flush in %s, got %+v", tc.path, got.Edges)
			}
		})
	}
}

func TestImplicitNewKeepsItsOwnCallSite(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const src = "class Jobs { Client client =\n  new(); }"
	got, err := r.ParseFile("csharp", "job.cs", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	for _, edge := range got.Edges {
		if edge.Kind == "calls" && edge.DstName == "Client" && int(edge.StartByte) == strings.Index(src, "new") && edge.Line == 2 {
			return
		}
	}
	t.Fatalf("implicit construction: %+v", got.Edges)
}
