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

func TestEvidenceStatementBoundaries(t *testing.T) {
	pad := strings.Repeat("documented ", 24)
	for _, tc := range []struct {
		file, code string
		baseLine   int
	}{
		{"cart.go", "package cart\nfunc Total(x int) int {\n // " + pad + "\n if x < 0 { return 0 }\n return x\n}", 2},
		{"cart.cs", "class Cart {\n static int Total(int x) {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n }\n}", 2},
		{"cart.ts", "function Total(x:number) {\n // " + pad + "\n if (x < 0) { return 0; }\n return x;\n}", 1},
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
			if !strings.HasPrefix(block, "if") || !strings.Contains(block, "return 0") || s.Line != 1+strings.Count(tc.code[:strings.Index(tc.code, "if ")], "\n") {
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
