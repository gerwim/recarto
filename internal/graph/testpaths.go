package graph

import (
	"path"
	"slices"
	"strings"
)

// Prefer delimited suffixes. A false positive demotes product code.
var testFileSuffixes = []string{
	"_test.go", "_test.rs", "_tests.rs", "_test.py",
	"_test.erl", "_tests.erl", "_suite.erl", "_test.ml", "_tests.ml", ".tftest.hcl",
	"_test.c", "_test.cc", "_test.cpp", "_test.cxx", "_test.zig",
	"_test.dart", "_test.exs", "_test.rb", "_spec.rb", "_spec.lua",
	".tests.ps1", "_test.cs", "_tests.cs", ".test.cs", ".tests.cs",
	".test.ts", ".test.tsx", ".test.js", ".test.jsx",
	".spec.ts", ".spec.tsx", ".spec.js", ".spec.jsx",
	".test.mts", ".test.cts", ".test.mjs", ".test.cjs",
	".spec.mts", ".spec.cts", ".spec.mjs", ".spec.cjs",
}

// isTestPath reports whether a repo-relative path looks like test code.
//
// The index records this along with inline tests identified by syntax.
// Path-based classification also works for text hits without a symbol.
// Match whole directory names and delimited file suffixes to avoid
// treating "testing", "contest" or "testdata" as a test directory.
func isTestPath(p string) bool {
	// Match FooTest.java but leave Contest.java and Latest.cs alone.
	name := path.Base(p)
	ext := path.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	switch strings.ToLower(ext) {
	case ".cs", ".fs", ".java", ".kt", ".scala", ".php", ".swift", ".m":
		if strings.HasSuffix(stem, "Test") || strings.HasSuffix(stem, "Tests") {
			return true
		}
	}
	p = strings.ToLower(p)
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "test" || seg == "tests" || seg == "__tests__" || strings.HasSuffix(seg, ".tests") {
			return true
		}
	}
	base := path.Base(p)
	if (strings.HasPrefix(base, "test_") && strings.HasSuffix(base, ".py")) || base == "conftest.py" || base == "tests.py" ||
		base == "test.cs" || base == "tests.cs" || base == "tests.rs" || base == "runtests.jl" {
		return true
	}
	return slices.ContainsFunc(testFileSuffixes, func(suf string) bool {
		return strings.HasSuffix(base, suf)
	})
}

// isTestModuleName reports whether a module name denotes test code. Module names
// are project basenames or paths (e.g. "ApolloFederation.Tests" or
// "src/HotChocolate/Core/test/Types.Tests"), so unlike isTestPath it splits on
// both '/' and '.' and matches a whole "test"/"tests" segment. It is conservative
// for the same reason ("testing", "contest", "CostAnalysis" do not match): wrongly
// demoting a product module out of a tight orientation map is the worse error.
func isTestModuleName(name string) bool {
	for _, seg := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool {
		return r == '/' || r == '.'
	}) {
		if seg == "test" || seg == "tests" {
			return true
		}
	}
	return false
}

// IsTestPath reports whether a repo-relative path looks like test code.
func IsTestPath(p string) bool { return isTestPath(p) }

// A test can live alongside the implementation. Use parsed annotations
// rather than searching comments or strings for a marker. Keep names
// specific to the source language to avoid demoting product code.
func testAnnotation(lang, name string) bool {
	switch lang {
	case "rust":
		return name == "test" || name == "rstest"
	case "csharp":
		switch strings.TrimSuffix(name, "Attribute") {
		case "Fact", "Theory", "Test", "TestCase", "TestCaseSource", "TestMethod", "DataTestMethod", "TestFixture", "TestClass":
			return true
		}
	case "java", "kotlin", "scala":
		switch name {
		case "Test", "RepeatedTest", "ParameterizedTest", "TestFactory", "TestTemplate":
			return true
		}
	case "swift":
		return name == "Test" || name == "Suite"
	}
	return false
}

// Rust also uses inline test modules containing unannotated helpers.
func rustTestMember(qualified string) bool {
	return strings.HasPrefix(qualified, "tests.") || strings.Contains(qualified, ".tests.")
}

// isFixturePath reports whether a repo-relative path lies in a test-fixture
// directory: a whole path segment testdata, fixture, fixtures or __fixtures__.
// It is kept apart from isTestPath, whose narrower rule drives search ranking.
func isFixturePath(p string) bool {
	for seg := range strings.SplitSeq(strings.ToLower(p), "/") {
		switch seg {
		case "testdata", "fixture", "fixtures", "__fixtures__":
			return true
		}
	}
	return false
}
