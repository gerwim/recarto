package graph

import (
	"strings"
	"testing"
)

func TestAssignedDeclaration(t *testing.T) {
	r := newConceptRanker(parseConcept("Does a path match this pattern?"), nil)
	for _, tc := range []struct {
		signature  string
		has, lacks string
	}{
		{"const match = (path, pattern) => call(inner)", "pattern", "inner"},
		{"export const match = async(path, pattern) => {", "pattern", "async"},
		{"match = function (path, pattern) return inner end", "pattern", "inner"},
		{"const match = async function(path, pattern = fallback) {", "pattern", "fallback"},
		{`const match = (path = "example", pattern) => hidden`, "path", "example"},
		{"function match(path, pattern = lookup(inner)) {", "pattern", "inner"},
		{"const match = factory(path, pattern)", "match", "pattern"},
		{"const match = 'hidden'", "match", "hidden"},
		{"const match = (path, {pattern}) => {}", "path", "pattern"},
	} {
		h := &conceptHit{result: SearchResult{Kind: "function", Name: "match", Signature: tc.signature}, declaration: declarationTerms(tc.signature)}
		got := r.declaration(h, searchWords(h.result.Name, 24))
		if !strings.Contains(got, tc.has) || strings.Contains(got, tc.lacks) {
			t.Errorf("%s => %q, want %q without %q", tc.signature, got, tc.has, tc.lacks)
		}
	}
}

func TestAssignedParametersRequireTheOperation(t *testing.T) {
	for _, tc := range []struct{ text, name, kind string }{
		{"Can I match a path against a pattern?", "matchUser", "function"},
		{"Can I match a path against a pattern?", "match", "constant"},
		{"match path pattern", "match", "function"},
		{"Which tests cover Matcher.match?", "match", "function"},
	} {
		r := newConceptRanker(parseConcept(tc.text), nil)
		sig := "const " + tc.name + " = (path, pattern) => {}"
		h := &conceptHit{result: SearchResult{Kind: tc.kind, Name: tc.name, Signature: sig}, declaration: declarationTerms(sig)}
		if got := r.declaration(h, searchWords(tc.name, 24)); got != h.declaration {
			t.Errorf("%s matched %s using parameters %q", tc.text, tc.name, got)
		}
	}
}

func TestQuestionAboutAssignedFunction(t *testing.T) {
	for _, mode := range []string{"0", "fast", ""} {
		t.Run("semantic="+mode, func(t *testing.T) {
			t.Setenv("RECARTO_SEMANTIC", mode)
			e, wt := indexedWorktree(t, map[string][]byte{
				"lib.ts": []byte("export const match = (path: Path, pattern: Pattern) => pattern.accepts(path)\n"),
			})
			got, err := e.Search(t.Context(), wt, "Does this path match a pattern?", "", "", 5)
			if err != nil || len(got) != 1 || got[0].Name != "match" {
				t.Fatalf("search = %+v, %v", got, err)
			}
		})
	}
}
