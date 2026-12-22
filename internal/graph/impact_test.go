package graph

import (
	"context"
	"strings"
	"testing"
)

func TestImpactTraversesCyclesOnceAndFindsIndirectTests(t *testing.T) {
	e, ctx, wt := newTestEngine(t), context.Background(), t.TempDir()
	indexInto(t, e, wt, "api.go", "package api\nfunc Target() { Wrapper() }\nfunc Wrapper() { Target(); Target() }\n")
	indexInto(t, e, wt, "api_test.go", "package api\nfunc TestWrapper() { Wrapper() }\nfunc TestTarget() { Target() }\n")
	indexInto(t, e, t.TempDir(), "other.go", "package api\nfunc Elsewhere() { Target() }")
	if err := e.Resolve(ctx, wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	first, err := e.Impact(ctx, wt, "", "Target", 1)
	if err != nil || len(first.Roots) != 1 || len(first.Tests) != 1 || len(first.Uses) != 1 || first.Uses[0].Symbol != "Wrapper" {
		t.Fatalf("direct %+v %v", first, err)
	}
	all, err := e.Impact(ctx, wt, "", first.Roots[0].Ref, 4)
	if err != nil || len(all.Tests) != 2 || len(all.Uses) != 1 || all.Truncated {
		t.Fatalf("transitive %+v %v", all, err)
	}
	indirect := all.Tests[1]
	if indirect.Symbol != "TestWrapper" || indirect.Via != "Wrapper" || indirect.Depth != 2 || indirect.Line != 2 || indirect.Confidence == "" {
		t.Fatalf("lost provenance: %+v", indirect)
	}
	if _, err := e.Impact(ctx, wt, "", "Target", 5); err == nil {
		t.Fatal("unbounded walk accepted")
	}
}

func TestImpactAmbiguousAndTypeMembers(t *testing.T) {
	e, ctx, wt := newTestEngine(t), context.Background(), t.TempDir()
	indexInto(t, e, wt, "x/A.cs", "namespace X; class A { public void Handle() {} } class UseA { public void Run() { var a = new A(); a.Handle(); } }")
	indexInto(t, e, wt, "y/B.cs", "namespace Y; class B { public void Handle() {} } class UseB { public void Run() { var b = new B(); b.Handle(); } }")
	if err := e.Resolve(ctx, wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	amb, err := e.Impact(ctx, wt, "", "Handle", 2)
	if err != nil || len(amb.Candidates) != 2 || len(amb.Uses) != 0 || len(amb.Roots) != 0 {
		t.Fatalf("ambiguous: %+v %v", amb, err)
	}
	for _, sym := range []string{"X.A", "A.Handle", amb.Candidates[0].Ref} {
		got, err := e.Impact(ctx, wt, "", sym, 2)
		if err != nil || len(got.Uses) != 1 || !strings.Contains(got.Uses[0].Symbol, "UseA.Run") {
			t.Errorf("%s: %+v %v", sym, got, err)
		}
	}
}

func TestImpactRustUnitTest(t *testing.T) {
	e, ctx, wt := newTestEngine(t), context.Background(), t.TempDir()
	indexInto(t, e, wt, "src/lib.rs", "pub fn persist_value() {}\n#[cfg(test)] mod tests { #[test] fn persists() { super::persist_value(); } }")
	if err := e.Resolve(ctx, wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	got, err := e.Impact(ctx, wt, "", "persist_value", 2)
	if err != nil || len(got.Tests) != 1 || got.Tests[0].Symbol != "tests.persists" {
		t.Fatalf("inline test: %+v %v", got, err)
	}
}
