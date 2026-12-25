package graph

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadEvidenceVersionsAndLimits(t *testing.T) {
	const code = "package cart\nfunc Hold() { Release() }\nfunc Release() {}\n"
	e, wt := indexedWorktree(t, map[string][]byte{"cart.go": []byte(code)})
	hits, err := e.SymbolsNamed(t.Context(), wt, []string{"Hold", "Release"}, 4)
	if err != nil || len(hits) != 2 {
		t.Fatalf("definitions: %v, %v", hits, err)
	}
	read := func(budget int, n, cost int) {
		t.Helper()
		defs, spent, err := e.ReadEvidence(t.Context(), wt, hits, budget)
		if err != nil || len(defs) != n || spent != cost {
			t.Fatalf("budget %d, count %d cost %d: %v", budget, len(defs), spent, err)
		}
		for _, h := range hits {
			if d, ok := defs[h.Ref()]; ok && (!strings.Contains(d.Text, h.Name+"()") || d.StartLine != h.Line) {
				t.Errorf("wrong source: %+v", d)
			}
		}
	}
	read(len(code), 2, len(code))
	read(len(code)-1, 0, 0)
	foreign, _, err := e.ReadEvidence(t.Context(), t.TempDir(), hits, MaxEvidenceBytes)
	if err != nil || len(foreign) != 0 {
		t.Errorf("wrong worktree: %+v %v", foreign, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := e.ReadEvidence(ctx, wt, hits, MaxEvidenceBytes); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled: %v", err)
	}
	writeFile(t, wt, "cart.go", strings.Replace(code, "Hold", "Stop", 1))
	read(len(code), 0, len(code))
}

func TestReadEvidenceDoesNotExposeSecrets(t *testing.T) {
	src := "package a\nfunc Config() string { return \"ghp_" + strings.Repeat("x", 36) + "\" }\n"
	e, wt := indexedWorktree(t, map[string][]byte{"a.go": []byte(src)})
	hits, err := e.Search(t.Context(), wt, "Config", "", "", 1)
	if err != nil || len(hits) != 1 {
		t.Fatalf("lookup: %v %v", hits, err)
	}
	defs, _, err := e.ReadEvidence(t.Context(), wt, hits, MaxEvidenceBytes)
	if err != nil || len(defs) != 0 {
		t.Errorf("sensitive source returned: %d %v", len(defs), err)
	}
}

func TestAdjacentDocumentation(t *testing.T) {
	secret := "// ghp_" + strings.Repeat("x", 36) + "\n"
	for _, tt := range []struct{ lang, before, want string }{
		{"rust", "fn earlier() {}\n/// First\n/// Second\n", "/// First\n/// Second\n"},
		{"python", "# unrelated\n\n    # Types\r\n    ", "    # Types\r\n    "},
		{"java", "    /** First\n     * Second */ \r\n  ", "/** First\n     * Second */ \r\n  "},
		{"js", "a(); // Not the subject\n", ""},
		{"go", "// Earlier rule\n\n", ""},
		{"go", secret, ""},
		{"go", secret + "// " + strings.Repeat("x", maxDocBytes) + "\n", ""},
		{"go", "// invalid\xff\n", ""},
	} {
		got := adjacentDocumentation([]byte(tt.before), tt.lang)
		if got != tt.want || !strings.HasSuffix(tt.before, got) {
			t.Errorf("%s: wrong comment or byte boundary (%d bytes, want %d)", tt.lang, len(got), len(tt.want))
		}
	}
}

func TestReadEvidenceKeepsDocumentationWithItsDefinition(t *testing.T) {
	const code = "package files\n\n// CacheRule limits concurrent readers.\ntype CacheRule struct{}\n"
	e, wt := indexedWorktree(t, map[string][]byte{"cache.go": []byte(code)})
	hits, err := e.SymbolsNamed(t.Context(), wt, []string{"CacheRule"}, 1)
	if err != nil || len(hits) != 1 {
		t.Fatalf("lookup: %v, %v", hits, err)
	}
	read := func() SourceDefinition {
		defs, _, err := e.ReadEvidence(t.Context(), wt, hits, MaxEvidenceBytes)
		if err != nil {
			t.Fatal(err)
		}
		return defs[hits[0].Ref()]
	}
	body := read()
	if body.Documentation != "// CacheRule limits concurrent readers.\n" || body.StartLine != 4 ||
		!strings.Contains(code, body.Documentation+body.Text) {
		t.Fatalf("unexpected definition: %+v", body)
	}
	if body.Usage(body.Text).body >= body.Usage(body.Documentation+body.Text).body {
		t.Error("did not account for the comment")
	}
	writeFile(t, wt, "cache.go", strings.Replace(code, "limits", "permits", 1))
	if d := read(); d.Text != "" || d.Documentation != "" {
		t.Fatalf("delivered a changed version: %+v", d)
	}
}

func TestEvidenceStatementBoundaries(t *testing.T) {
	pad := strings.Repeat("documented ", 24)
	for _, tc := range []struct {
		file, code string
		baseLine   int
	}{
		{"cart.c", "int Total(int x) { if (x < 0) { return 0; } return x; }", 1},
		{"cart.cpp", "int Total(int x) { if (x < 0) { return 0; } return x; }", 1},
		{"cart.dart", "int Total(int x) { if (x < 0) { return 0; } return x; }", 1},
		{"cart.java", "class Cart { int Total(int x) { if (x < 0) { return 0; } return x; } }", 1},
		{"cart.jl", "function Total(x)\n if x < 0\n return 0\n end\n return x\nend", 1},
		{"cart.lua", "local function Total(x)\n if x < 0 then return 0 end\n return x\nend", 1},
		{"cart.m", "@implementation Cart\n- (int)Total:(int)x { if (x < 0) { return 0; } return x; }\n@end", 2},
		{"cart.php", "<?php function Total($x) { if ($x < 0) { return 0; } return $x; }", 1},
		{"cart.ps1", "function Total($x) { if ($x -lt 0) {return 0}; return $x }", 1},
		{"cart.R", "Total <- function(x) { if (x < 0) return(0); return(x) }", 1},
		{"cart.rb", "def Total(x)\n if x < 0\n   return 0\n end\n x\nend", 1},
		{"cart.scala", "object Cart { def Total(x: Int): Int = { if (x < 0) { return 0 }; x } }", 1},
		{"cart.swift", "func Total(_ x: Int) -> Int {\n if x < 0 { return 0 }\n return x\n}", 1},
		{"cart.zig", "fn Total(x: i32) i32 { if (x < 0) { return 0; } return x; }", 1},
		{"decorated.rs", "#[inline]\npub fn Total(x:i32) -> i32 {\n if x < 0 { return 0; }\n x // result\n}", 1},
		{"cart.go", "package cart\nfunc Total(x int) int {\n // " + pad + "\n if x < 0 { return 0 }\n return x\n}", 2},
		{"cart.cs", "class Cart {\n static int Total(int x) {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n }\n}", 2},
		{"cart.ts", "function Total(x:number) {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n}", 1},
		{"export.ts", "export default function Total(x:number) {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n}", 1},
		{"cart.js", "export const Total = x => {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n}", 1},
		{"field.ts", "class Cart {\n Total = (x: number) => {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n }\n}", 2},
		{"object.ts", "const cart = {\n Total: (x: number) => {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n }\n}", 2},
		{"cart.kt", "fun Total(x: Int): Int {\n // " + pad + "\n if (x < 0) { return 0 }\n return x\n}", 1},
		{"cart.rs", "pub fn Total(x:i32) -> i32 {\n // " + pad + "\n if x < 0 { return 0; }\n x\n}", 1},
		{"cart.py", "@logged\ndef Total(x):\n    # " + pad + "\n    if x < 0:\n        return 0\n    return x\n", 1},
	} {
		t.Run(tc.file, func(t *testing.T) {
			e, wt := indexedWorktree(t, map[string][]byte{tc.file: []byte(tc.code)})
			hits, err := e.Search(t.Context(), wt, "Total", "", "", 1)
			if err != nil || len(hits) != 1 {
				t.Fatalf("lookup: %v %v", hits, err)
			}
			defs, _, err := e.ReadEvidence(t.Context(), wt, hits, MaxEvidenceBytes)
			if err != nil {
				t.Fatal(err)
			}
			d := defs[hits[0].Ref()]
			if d.StartLine != tc.baseLine || len(d.Statements) < 2 {
				t.Fatalf("line=%d blocks=%v", d.StartLine, d.Statements)
			}
			s := d.Statements[0]
			block := d.Text[s.Start:s.End]
			if !s.Control || !d.Statements[1].FollowsGuard {
				t.Errorf("unguarded fallback in %+v", d.Statements)
			}
			if !strings.HasPrefix(block, "if") || !strings.Contains(block, "return 0") && !strings.Contains(block, "return(0)") || s.Line != 1+strings.Count(tc.code[:strings.Index(tc.code, "if ")], "\n") {
				t.Errorf("missing condition or wrong line %d: %q", s.Line, block)
			}
		})
	}
}

func TestReadEvidenceDistinguishesOverloads(t *testing.T) {
	const code = "class Calc {\n public int Add(int x) { return x + 1; }\n public string Add(string x) { return x.Trim(); }\n}"
	e, wt := indexedWorktree(t, map[string][]byte{"Calc.cs": []byte(code)})
	hits, err := e.TaskSymbols(t.Context(), wt, TaskHints{Names: []string{"Add"}}, 3)
	if err != nil || len(hits) != 2 || hits[0].Ref() == hits[1].Ref() {
		t.Fatalf("lookup: %v %v", hits, err)
	}
	defs, spent, err := e.ReadEvidence(t.Context(), wt, hits, len(code))
	if err != nil || len(defs) != 2 || spent != len(code) {
		t.Fatalf("count=%d spent=%d: %v", len(defs), spent, err)
	}
	lines := strings.Split(code, "\n")
	for _, h := range hits {
		d := defs[h.Ref()]
		if d.StartLine != h.Line || strings.TrimSpace(d.Text) != strings.TrimSpace(lines[h.Line-1]) {
			t.Errorf("wrong overload at line %d: %+v", h.Line, d)
		}
	}
	hits[0].QualifiedName += "Other"
	defs, _, err = e.ReadEvidence(t.Context(), wt, hits[:1], len(code))
	if err != nil || len(defs) != 0 {
		t.Errorf("mismatched name returned %d definitions: %v", len(defs), err)
	}
}

// Keep the delivered functions constant while growing the surrounding
// file. Most real task queries read only a few small definitions.
func BenchmarkReadEvidence(b *testing.B) {
	for _, n := range []int{20, 1200} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			e, wt := newTestEngine(b), b.TempDir()
			var code strings.Builder
			code.WriteString("package orders\n")
			var names []string
			for i := range n {
				name := fmt.Sprintf("Bill%d", i)
				fmt.Fprintf(&code, "func %s(n int) int { if n < 0 { return 0 }; return n + %d }\n", name, i)
				if i%(n/5) == 0 {
					names = append(names, name)
				}
			}
			src := []byte(code.String())
			if err := os.WriteFile(filepath.Join(wt, "bill.go"), src, 0o600); err != nil {
				b.Fatal(err)
			}
			if err := e.IndexFile(b.Context(), wt, "bill.go", src, 1, int64(len(src))); err != nil {
				b.Fatal(err)
			}
			hits, err := e.SymbolsNamed(b.Context(), wt, names, 5)
			if err != nil || len(hits) != 5 {
				b.Fatalf("lookup: %d %v", len(hits), err)
			}
			b.ReportAllocs()
			for b.Loop() {
				defs, _, err := e.ReadEvidence(b.Context(), wt, hits, MaxEvidenceBytes)
				if err != nil || len(defs) != 5 || len(defs[hits[0].Ref()].Statements) < 2 {
					b.Fatalf("source: %d %v", len(defs), err)
				}
			}
		})
	}
}

func TestReadEvidenceReindexDoesNotInvalidateUnchangedFiles(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"open.go":  []byte("package files\nfunc Open() int { return 1 }\n"),
		"close.go": []byte("package files\nfunc Close() int { return 0 }\n"),
	})
	hits, err := e.SymbolsNamed(t.Context(), wt, []string{"Open", "Close"}, 2)
	if err != nil || len(hits) != 2 {
		t.Fatalf("lookup: %v %v", hits, err)
	}
	// Simulate reconciliation between search and passage assembly.
	indexInto(t, e, wt, "open.go", "package files\nfunc Open() int { return 9 }\n")
	defs, _, err := e.ReadEvidence(t.Context(), wt, append(hits, hits...), MaxEvidenceBytes)
	if err != nil || len(defs) != 1 {
		t.Fatalf("wanted only unchanged evidence, count=%d err=%v", len(defs), err)
	}
	for _, h := range hits {
		if _, ok := defs[h.Ref()]; ok != (h.Name == "Close") {
			t.Errorf("unexpected source for %s: %v", h.Name, ok)
		}
	}
}

func TestTypedAndWrappedDeclarationsIncludeTheActualStatements(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"dashboard.js": []byte("// @flow\nexport function view<T>(n: T, log: T => void) {\n  log(n);\n  return <main>{n}</main>;\n}"),
		"driver.ts":    []byte("export const load = trace('network')(function* (id: string) {\n  const item = yield fetchOne(id)\n  return item\n})"),
	})
	ctx := t.Context()
	hits, err := e.SymbolsNamed(ctx, wt, []string{"view", "load"}, 5)
	if err != nil || len(hits) != 2 {
		t.Fatalf("targets: %+v, %v", hits, err)
	}
	defs, _, err := e.ReadEvidence(ctx, wt, hits, MaxEvidenceBytes)
	if err != nil {
		t.Fatal(err)
	}
	for _, hit := range hits {
		body := defs[hit.Ref()]
		if len(body.Statements) != 2 || body.Statements[0].Line != body.StartLine+1 {
			t.Fatalf("%s statements: %+v", hit.Name, body)
		}
	}
}

func TestVerifiedTextOmitsSyntaxButKeepsSourceChecks(t *testing.T) {
	const file = "worker.go"
	code := "package work\n// Load reads a setting.\nfunc Load() string { return read(\"WORK_MODE\") }\n" +
		"func Private() string { return \"ghp_" + strings.Repeat("x", 36) + "\" }\n"
	e, wt := indexedWorktree(t, map[string][]byte{file: []byte(code)})
	hits, err := e.SymbolsNamed(t.Context(), wt, []string{"Load", "Private"}, 4)
	if err != nil || len(hits) != 2 {
		t.Fatalf("definitions: %v %v", hits, err)
	}
	full, cost, err := e.ReadEvidence(t.Context(), wt, hits, MaxEvidenceBytes)
	if err != nil || len(full) != 1 {
		t.Fatalf("full results: %d %v", len(full), err)
	}
	text, spent, err := e.readEvidence(t.Context(), wt, hits, MaxEvidenceBytes, verifiedText)
	if err != nil || len(text) != 1 || spent != cost {
		t.Fatalf("body results: %d at %d bytes: %v", len(text), spent, err)
	}
	for k, f := range full {
		d := text[k]
		if len(f.Statements) == 0 || f.Documentation == "" || d.Text != f.Text || d.StartByte != f.StartByte || d.StartLine != f.StartLine ||
			len(d.Statements) > 0 || d.Documentation != "" || !strings.Contains(d.Text, "WORK_MODE") {
			t.Error("text-only lookup must preserve identity and omit syntax")
		}
	}
	writeFile(t, wt, file, code+"// modified")
	if got, _, err := e.readEvidence(t.Context(), wt, hits, MaxEvidenceBytes, verifiedText); err != nil || len(got) != 0 {
		t.Errorf("changed file: %d %v", len(got), err)
	}
}

func TestMethodFragmentRetainsStatementOffsetsWithoutTheFile(t *testing.T) {
	for _, tc := range []struct {
		lang, method string
	}{
		{"javascript", "async render(item)"},
		{"typescript", "async render(item: string): Promise<string>"},
		{"tsx", "private render(item: string)"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			body := tc.method + " {\r\n    if (!item) { return 'ø' }\r\n    return item;\r\n  }"
			const before = "// outside fragment\nconst driver = {\n  "
			d := SnippetCandidate{language: tc.lang, Kind: "method", startByte: len(before), endByte: len(before) + len(body)}
			got := fragmentSpans([]byte(before+body+",\n};"), d, 3)
			if len(got) != 2 || !got[0].Control || !got[1].FollowsGuard {
				t.Fatalf("method requires a full file parse: %+v", got)
			}
			for i, want := range []string{"if (!item) { return 'ø' }", "return item;"} {
				if span := got[i]; span.Line != 4+i || body[span.Start:span.End] != want {
					t.Errorf("statement %d lost its original byte or line range: %+v", i, span)
				}
			}
		})
	}
}

func TestPHPFragmentRetainsStatementOffsetsWithoutTheFile(t *testing.T) {
	for _, tc := range []struct {
		kind, declaration string
	}{
		{"method", "#[Validate]\r\n  public static function render(?string $item): string"},
		{"function", "function render(?string $item): string"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			const guard = "if (!$item) { return 'ø'; }"
			const result = "return $item;"
			body := tc.declaration + " {\r\n    " + guard + "\r\n    " + result + "\r\n  }"
			before, after := "<?php\n// function\n  ", "\n"
			if tc.kind == "method" {
				before, after = "<?php\nclass Renderer {\n  ", "\n}"
			}
			d := SnippetCandidate{language: "php", Kind: tc.kind, startByte: len(before), endByte: len(before) + len(body)}
			got := fragmentSpans([]byte(before+body+after), d, 3)
			if len(got) != 2 || !got[0].Control || !got[1].FollowsGuard {
				t.Fatalf("declaration requires a full file parse: %+v", got)
			}
			for i, want := range []string{guard, result} {
				if span := got[i]; span.Line != 4+strings.Count(tc.declaration, "\n")+i || body[span.Start:span.End] != want {
					t.Errorf("statement %d lost its original byte or line range: %+v", i, span)
				}
			}
		})
	}
}

func TestStatementInputOnReturn(t *testing.T) {
	for _, tc := range []struct {
		lang, source, input string
	}{
		{"php", "function Count() { $parts = split(); return size($parts); }", "$parts"},
		{"go", "func Count() int { parts := split(); return len(parts) }", "parts"},
		{"go", "func Count() string { parts := split(); return response.parts }", ""},
	} {
		d := SnippetCandidate{language: tc.lang, Kind: "function", endByte: len(tc.source)}
		got := fragmentSpans([]byte(tc.source), d, 1)
		if len(got) != 2 || got[1].Control || got[1].Input != tc.input {
			t.Errorf("%s: want input %q on return, got %+v", tc.lang, tc.input, got)
		}
	}
}

func TestEvidenceCleanupClauseBoundaries(t *testing.T) {
	const block = "finally { release(); }"
	const nested = "if (ready) { try { work(); } finally { release(); } }"
	for _, tc := range []struct {
		lang, source, want string
	}{
		{"typescript", "function run() { try { work(); } " + block + " }", block},
		{"php", "function run() { try { read('ø'); }\r\n" + block + " }", block},
		{"python", "def run():\n    try:\n        work()\n    finally:\n        release()", "finally:\n        release()"},
		{"javascript", "function run() { " + nested + " }", ""},
		{"javascript", "function run() { try { work(); } catch (e) { release(); } }", ""},
	} {
		d := SnippetCandidate{language: tc.lang, Kind: "function", endByte: len(tc.source)}
		got := fragmentSpans([]byte(tc.source), d, 1)
		if len(got) != 1 {
			t.Errorf("%s: expected one top-level statement, got %+v", tc.lang, got)
			continue
		}
		clause := ""
		if start := got[0].FinallyStart; start != 0 {
			clause = tc.source[start:got[0].End]
		}
		if clause != tc.want {
			t.Errorf("%s: got %q, want %q", tc.lang, clause, tc.want)
		}
	}
}

func TestNestedSwitchArmsTrimTrailingNewlines(t *testing.T) {
	src := "package opts\nfunc parseOpt(token string) int {\n\tswitch token {\n\tcase \"top\":\n" +
		strings.Repeat("\t\t_ = token\n", 40) +
		"\t\treturn 1\n\tdefault:\n\t\tif token == \"bottom\" {\n\t\t\treturn 2\n\t\t}\n\t\treturn 0\n\t}\n}\n"
	d := SnippetCandidate{language: "go", Kind: "function", startByte: strings.Index(src, "func "), endByte: len(src) - 1}
	got := fragmentSpans([]byte(src), d, 2)
	if len(got) != 1 || len(got[0].Blocks) != 1 || len(got[0].Blocks[0].Spans) != 2 {
		t.Fatalf("expected nested switch arms, got %+v", got)
	}
	body := src[d.startByte:d.endByte]
	for i, arm := range got[0].Blocks[0].Spans {
		text := body[arm.Start:arm.End]
		if strings.HasSuffix(text, "\n") || strings.HasSuffix(text, "\r") {
			t.Errorf("arm %d retained trailing newline: %q", i, text)
		}
	}
}
