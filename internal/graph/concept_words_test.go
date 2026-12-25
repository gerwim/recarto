package graph

import (
	"slices"
	"testing"
)

func TestParseConceptPreservesTrailingQuestionTerms(t *testing.T) {
	prompt := "When an upstream API puts a ten-digit integer in a rate-limit reset header, the client subtracts the current clock time, whereas smaller integers in the same header are treated as seconds to wait. Where is that threshold applied?"
	q := parseConcept(prompt)
	if len(q.words) != maxConceptTerms {
		t.Fatalf("got %d words (%v), want %d", len(q.words), q.words, maxConceptTerms)
	}
	for _, want := range []string{"upstream", "rate", "limit", "reset", "header", "threshold", "applied"} {
		if !slices.Contains(q.words, want) {
			t.Errorf("missing %q in %v", want, q.words)
		}
	}
}

func TestMissingScopeRecognizesSharedLanguageFamilies(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"src/freeze.ts": []byte("export function freezeCollection(items: Map<string, number>) { return items.size }\n"),
	})
	hits, err := e.Search(t.Context(), wt,
		"I tried to mutate a map and got an error even though JavaScript normally allows changes. Where is freezeCollection defined?",
		"", "", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Name != "freezeCollection" {
		t.Fatalf("JavaScript prose mention suppressed TypeScript search: %+v", hits)
	}
}

func TestMatchesSyntaxLiteralRequiresQuotedSyntax(t *testing.T) {
	cases := []struct {
		term, hit, miss string
	}{
		{"backslash", `if (ch == '\\') return true;`, `int count = a / b;`},
		{"backslashes", `s.count("\\")`, `int x = 1;`},
		{"slashes", `path.startsWith("//")`, `// ordinary comment`},
		{"dashes", `slug.Trim('-')`, `return end - start;`},
		{"underscores", `name.replace('-', '_')`, `int my_value = 1;`},
		{"zero", `if (c == '0') return -1;`, `for (int i = 0; i < n; i++) {}`},
		{"newline", `buf.write('\n')`, "line1\nline2"},
		{"percent", `if (c == '%') decode();`, `if (n % 2 == 0) {}`},
	}
	for _, tc := range cases {
		if !MatchesSyntaxLiteral(tc.term, tc.hit) {
			t.Errorf("%s failed to match %q", tc.term, tc.hit)
		}
		if MatchesSyntaxLiteral(tc.term, tc.miss) {
			t.Errorf("%s falsely matched %q", tc.term, tc.miss)
		}
	}
}
