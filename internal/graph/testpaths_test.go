package graph

import (
	"context"
	"testing"
)

func TestIsTestPath(t *testing.T) {
	tests := []string{
		"src/HotChocolate/Core/test/Types.Tests/Types/ObjectTypeTests.cs",
		"src/GreenDonut/test/GreenDonut.Tests/DataLoader.cs",
		"pkg/svc/handler_test.go", "tests.rs", "src/process/Tests.rs",
		"frontend/src/app/login.test.ts",
		"frontend/src/app/login.spec.tsx",
		"api/Foo/BarTests.cs", "src/Bar.Tests/Helpers.cs",
		"pkg/test_models.py", "pkg/models_test.py", "app/conftest.py", "polls/tests.py",
		"src/demo_SUITE.erl", "demo_tests.erl", "check_test.ml", "deploy.tftest.hcl",
		"src/CaseTests.swift", "src/CaseTest.java", "CaseTest.php", "CaseTests.fs", "CaseTest.kt",
		"spec/case_spec.rb", "lib/set_test.dart", "set_test.exs", "set_test.cpp",
		"app/__tests__/widget.ts", "app/widget.spec.mjs", "app/widget.test.cts", "Get-Case.Tests.ps1",
	}
	for _, p := range tests {
		if !isTestPath(p) {
			t.Errorf("isTestPath(%q) = false, want true", p)
		}
	}
	// Product code must NOT be flagged — a false positive demotes real code.
	human := []string{
		"src/HotChocolate/Core/src/Types/Configuration/TypeReferenceResolver.cs",
		"pkg/svc/handler.go",
		"frontend/src/app/login.ts",
		"api/internal/testing/harness.go", // "testing" segment, not "test"
		"src/contest/winner.cs",           // "contest" is not the "test" segment
		"numpy/testing.py",                // a test-helper module, not a test
		"pkg/attest_policy.py", "src/contests.rs", "src/bin/test.rs",
		"src/Contest.java", "src/Latest.cs", "src/Contest.swift", "Contest.php", "lib/tester.dart",
	}
	for _, p := range human {
		if isTestPath(p) {
			t.Errorf("isTestPath(%q) = true, want false", p)
		}
	}
}

func TestDemoteTestsStablePartition(t *testing.T) {
	in := []SearchResult{
		{Name: "A", Path: "src/a.cs"},
		{Name: "B", Path: "src/test/b.cs"},
		{Name: "C", Path: "src/c.cs"},
		{Name: "D", Path: "src/d_test.go"},
	}
	got := implementationSearch.order(in, nil)
	want := []string{"A", "C", "B", "D"} // product first, each group stable
	for i, w := range want {
		if got[i].Name != w {
			t.Fatalf("test order = %v, want %v", names(got), want)
		}
	}
	if len(got) != len(in) {
		t.Fatalf("test ordering dropped results: %d != %d", len(got), len(in))
	}
}

func TestDemoteTestsProtectsExactCandidate(t *testing.T) {
	in := []SearchResult{
		{Name: "Other", Path: "src/a.cs"},
		{Name: "SnapshotTests", Path: "src/test/SnapshotTests.cs"}, // a test, but explicitly requested
	}
	got := implementationSearch.order(in, map[string]bool{"snapshottests": true})
	if got[1].Name != "SnapshotTests" {
		t.Fatalf("protected candidate was reordered: %v", names(got))
	}
}

// Demotion must preserve recall. The lower-priority source still belongs
// in the results, just after the best match in application code.
func assertSearchDemotion(t *testing.T, hits []SearchResult, demoted func(string) bool) {
	t.Helper()
	if len(hits) == 0 {
		t.Fatal("search returned nothing")
	}
	if demoted(hits[0].Path) {
		t.Fatalf("lower-priority result ranked first: %v", resultPaths(hits))
	}
	for _, hit := range hits[1:] {
		if demoted(hit.Path) {
			return
		}
	}
	t.Fatalf("lower-priority results were dropped entirely: %v", resultPaths(hits))
}

// TestSearchDemotesTestsBelowSource is the end-to-end guarantee: when product
// code and a test both match a concept query, the product code leads — but the
// test is still returned (recall preserved), so an LLM seeking implementation
// stops reading test noise without losing the ability to find the test.
func TestSearchDemotesTestsBelowSource(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	src := []byte("namespace App;\npublic class TypeResolver { public void Resolve() {} }\n")
	if err := e.IndexFile(ctx, "/wt", "src/Types/TypeResolver.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	tst := []byte("namespace App;\npublic class TypeResolverTests { public void Resolve_Works() {} }\n")
	if err := e.IndexFile(ctx, "/wt", "test/Types.Tests/TypeResolverTests.cs", tst, 1, int64(len(tst))); err != nil {
		t.Fatal(err)
	}
	got, err := e.Search(ctx, "/wt", "type resolver", "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	assertSearchDemotion(t, got, isTestPath)
}

// TestSearchAllTestsKeepsOrder guards the adaptive contract: when every match is
// a test (a deliberately test-seeking query), demotion is a no-op and the
// best-ranked test still leads — nothing useful is buried.
func TestSearchAllTestsKeepsOrder(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	a := []byte("namespace App;\npublic class SnapshotTests { public void Match_Works() {} }\n")
	if err := e.IndexFile(ctx, "/wt", "test/SnapshotTests.cs", a, 1, int64(len(a))); err != nil {
		t.Fatal(err)
	}
	got, err := e.Search(ctx, "/wt", "snapshot", "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0].Name == "" {
		t.Fatalf("all-test query returned nothing useful: %v", resultNames(got))
	}
}

func TestIsTestPathExported(t *testing.T) {
	if !IsTestPath("pkg/svc/handler_test.go") {
		t.Error("IsTestPath(handler_test.go) = false, want true")
	}
	if IsTestPath("pkg/svc/handler.go") {
		t.Error("IsTestPath(handler.go) = true, want false")
	}
}
