package graph

import (
	"slices"
	"testing"
)

func TestScopeNamesOnlyNarrowOrdinaryQuestions(t *testing.T) {
	for _, tc := range []struct {
		text string
		want []string
	}{
		{"How does the server handle Orbit notifications?", []string{"Orbit"}},
		{"Which fields are copied from these PDFs?", []string{"PDF"}},
		{"Where do we remove the WebSocket framing?", []string{"WebSocket"}},
		{"How do I stop all outstanding background tasks?", nil},
		{"How Does The Client Handle Background Tasks?", nil},
		{"How is cancellation handled without Orbit?", nil},
		{"How do I send notifications via Orbit or another provider?", nil},
		{"How do I upload content like pictures to Orbit?", nil},
		{"How do the Orbit tests send notifications?", nil},
		{"What calls \x60Notify\x60 when Orbit data arrives?", nil},
		{"Where is the function called Notify defined in Orbit?", nil},
		{"How does \x60Notify\x60 handle Orbit events?", nil},
		{"How does the server handle Orbit events in service.go?", nil},
		{"Where do we parse the timeout of 5m?", nil},
	} {
		got := parseConcept(tc.text).scopeNames()
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q, want %q", tc.text, got, tc.want)
		}
	}
}

func TestQuestionScopeRequiresWorktreeEvidence(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"reader.py":    []byte("def authentication(): pass\n"),
		"websocket.go": []byte("package worker\nfunc send() {}\n"),
		"transport.go": []byte("package worker\n// LoadMessages loads messages from the configured backend.\nfunc LoadMessages() { fetch(Lattice) }\n"),
	})
	src := []byte("package worker\nfunc Orbit(){}\n")
	if err := e.IndexFile(t.Context(), "/other", "transport.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	search := func(scope string, want bool) {
		t.Helper()
		rs, err := e.Search(t.Context(), wt, "How does the "+scope+" backend load messages?", "", "", 5)
		if err != nil || (len(rs) > 0) != want {
			t.Errorf("%q: want result=%v, got %v, %v", scope, want, qualNames(rs), err)
		}
	}
	for _, mode := range []string{"0", "fast", "1"} {
		t.Setenv("RECARTO_SEMANTIC", mode)
		search("Lattice", true)   // spelling only in a body
		search("WebSocket", true) // joined on disk
		search("Auth", true)      // abbreviation
		search("Python", true)    // language of an indexed file
		search("Orbit", false)
		search("orbit", true)
	}
	// A missing posting in a newly opened, partially refreshed index is
	// insufficient grounds for rejecting an otherwise useful location.
	if _, err := e.st.DB.ExecContext(t.Context(), "UPDATE files SET source_rowid=NULL WHERE worktree=?", wt); err != nil {
		t.Fatal(err)
	}
	search("Orbit", true)
}

func TestQuestionScopeAccountsForDeclarations(t *testing.T) {
	hits := []conceptHit{{result: SearchResult{QualifiedName: "Parser.DecodeJsonWebToken"}, documentation: "platform validates camera events"}}
	for _, tc := range []struct {
		word string
		want bool
	}{{"JWT", true}, {"Camera", true}, {"ORM", false}, {"ERA", false}} {
		if mentionedInDeclarations(tc.word, hits) != tc.want {
			t.Errorf("%q: want %v", tc.word, tc.want)
		}
	}
}
