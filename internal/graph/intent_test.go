package graph

import "testing"

func TestSearchIntent(t *testing.T) {
	for query, want := range map[string]searchIntent{
		"Which tests cover cancellation?":                         testSearch,
		"Where are the unit tests for partial writes?":            testSearch,
		"Tests for decimal parsing":                               testSearch,
		"List integration tests that exercise event replay":       testSearch,
		"Which function tests whether a path is absolute?":        implementationSearch,
		"Where does TestRunner save coverage reports?":            implementationSearch,
		"How is the content type determined?":                     implementationSearch,
		"How do I test whether a document is valid?":              implementationSearch,
		"How is a request routed to a type handler?":              implementationSearch,
		"How does a class loader resolve paths?":                  implementationSearch,
		"How does the serializer choose a class for each record?": implementationSearch,
		"Which interface describes storage?":                      typeSearch,
		"Find the class that serializes a delivery receipt":       typeSearch,
		"Locate the struct implementing a doubly linked list":     typeSearch,
	} {
		if got := intentOf(query); got != want {
			t.Errorf("%q got intent %d, want %d", query, got, want)
		}
	}
}

func TestSearchForTestsVersusImplementation(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"router.go":      []byte("package routes\nfunc RejectExpiredTickets(){}"),
		"router_test.go": []byte("package routes\nfunc TestRejectExpiredTickets(){}\nfunc TestUnrelated(){}"),
	})
	ctx := t.Context()
	for _, query := range []string{"Which tests cover expired tickets?", "Find unit tests for expired tickets"} {
		hits, err := e.Search(ctx, wt, query, "", "", 1)
		if err != nil || len(hits) != 1 || hits[0].Name != "TestRejectExpiredTickets" {
			t.Fatalf("%s: %v, %v", query, hits, err)
		}
		hits, err = e.SearchInFiles(ctx, wt, query, []string{"router.go", "router_test.go"}, 1)
		if err != nil || len(hits) != 1 || hits[0].Name != "TestRejectExpiredTickets" {
			t.Errorf("file selection %s: %v, %v", query, hits, err)
		}
	}
	hits, err := e.Search(ctx, wt, "Where do we reject expired tickets?", "", "", 1)
	if err != nil || len(hits) != 1 || hits[0].Name != "RejectExpiredTickets" {
		t.Errorf("implementation: %v, %v", hits, err)
	}
	hits, err = e.SearchGuided(ctx, wt, "Which tests cover expired tickets?", []string{"RejectExpiredTickets"}, "", "", 1)
	if err != nil || len(hits) != 1 || hits[0].Name != "RejectExpiredTickets" {
		t.Errorf("explicit candidate: %v, %v", hits, err)
	}
}

func TestSearchForTypeVersusCallable(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"session.py": []byte("class SessionPool:\n    pass\n\ndef session_pool():\n    return SessionPool()\n"),
	})
	for query, want := range map[string]string{
		"Which class implements the session pool?": "SessionPool",
		"Which function creates a session pool?":   "session_pool",
	} {
		hits, err := e.Search(t.Context(), wt, query, "", "", 2)
		if err != nil || len(hits) == 0 || hits[0].Name != want {
			t.Errorf("%s: %v, %v", query, hits, err)
		}
	}
}

func TestInlineRustTestIdentityAcrossQueries(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{"src/lib.rs": []byte(`pub fn cancel_booking() {}
#[cfg(test)]
mod tests {
    #[test]
    fn cancel_booking_works() { super::cancel_booking(); }
}
`)})
	ctx := t.Context()
	hits, err := e.Search(ctx, wt, "Which tests cover booking cancellation?", "", "", 1)
	if err != nil || len(hits) != 1 || hits[0].QualifiedName != "tests.cancel_booking_works" || ValueTier(hits[0]) != 1 {
		t.Errorf("test search: %+v, %v", hits, err)
	}
	hits, err = e.Search(ctx, wt, "cancel booking", "", "", 1)
	if err != nil || len(hits) != 1 || hits[0].QualifiedName != "cancel_booking" || ValueTier(hits[0]) != 0 {
		t.Errorf("implementation: %+v, %v", hits, err)
	}
	for _, limit := range []int{1, 5} {
		hits, err = e.SearchGuided(ctx, wt, "cancel booking. Exclude tests.", []string{"tests.cancel_booking_works"}, "", "", limit)
		if err != nil || len(hits) == 0 || hits[0].QualifiedName != "cancel_booking" {
			t.Fatalf("scope lost to suggestion: %+v, %v", hits, err)
		}
		for _, h := range hits {
			if h.IsTest() {
				t.Errorf("returned excluded inline test: %+v", h)
			}
		}
	}
	refs, _, err := e.References(ctx, wt, "cancel_booking", 1)
	if err != nil || len(refs) != 1 || !refs[0].IsTest {
		t.Errorf("references: %+v, %v", refs, err)
	}
	result, err := e.TraceCallPath(ctx, wt, "cancel_booking", "callers", 1, 0)
	trace := result.Chains
	if err != nil || len(trace) != 1 || len(trace[0]) != 2 || trace[0][0].IsTest || !trace[0][1].IsTest {
		t.Errorf("trace: %+v, %v", trace, err)
	}
}

func TestImplementationQuestionsPreferLibraryToExamples(t *testing.T) {
	t.Setenv("RECARTO_SEMANTIC", "0")
	for _, tc := range []struct{ dir, ask string }{
		{"examples", "example"},
		{"cmd/samples", "example"},
		{"benchmarks", "example"},
		{"src/Snippets/Docs", "snippet"},
		{"crates/core/src/utils/testing", "testing helper"},
	} {
		sample := tc.dir + "/compress.go"
		e, wt := indexedWorktree(t, map[string][]byte{
			"compress.go": []byte("package codec\nfunc compressFrame() { encode() }"),
			sample:        []byte("package main\n// CompressVideoFrame compresses a video frame.\nfunc CompressVideoFrame() { codec.Encode() }"),
		})
		ctx := t.Context()
		query := "Where does the codec compress a video frame?"
		hits, err := e.Search(ctx, wt, query, "", "", 2)
		if err != nil || len(hits) != 2 || hits[0].Path != "compress.go" || hits[1].Path != sample || hits[0].Score < hits[1].Score {
			t.Fatalf("implementation (%s): %v, %v", tc.dir, hits, err)
		}
		for _, usage := range []string{"How do I compress a video frame?", "Where does the " + tc.ask + " compress a video frame?", "CompressVideoFrame"} {
			hits, err := e.Search(ctx, wt, usage, "", "", 2)
			if err != nil || len(hits) == 0 || hits[0].Path != sample {
				t.Errorf("usage %s (%s): %v, %v", usage, tc.dir, hits, err)
			}
		}
		scoped, err := e.SearchInFiles(ctx, wt, query, []string{sample}, 2)
		if err != nil || len(scoped) != 1 || scoped[0].Path != sample {
			t.Errorf("named file: %v, %v", scoped, err)
		}
	}
}

func TestLibraryPreferenceKeepsTiersAndPositions(t *testing.T) {
	order := func(paths ...string) []*conceptHit {
		var hits []*conceptHit
		for i, path := range paths {
			hits = append(hits, &conceptHit{result: SearchResult{Path: path, Score: 9 - float64(i)}})
		}
		return hits
	}
	q := parseConcept("How does the server handle an expired session?")
	a, b := "Examples/web.go", "benches/load.rs"
	hits := order(a, b, "core.go", "api.go", "tests.go", "late.go")
	hits[4].priority, hits[5].priority = 1, 2
	q.preferLibrary(hits)
	for i, path := range []string{"core.go", "api.go", a, b, "tests.go", "late.go"} {
		if hits[i].result.Path != path || hits[i].result.Score != 9-float64(i) {
			t.Errorf("at %d: %+v", i, hits[i].result)
		}
	}
	unchanged := order("core.go", a, "api.go")
	q.preferLibrary(unchanged)
	if unchanged[1].result.Path != a {
		t.Error("discarded a supporting example behind a library definition")
	}
	outside := order(a, a, a, a, b, b, "lib.go")
	q.preferLibrary(outside)
	if outside[6].result.Path != "lib.go" {
		t.Error("promoted a distant match")
	}
}
