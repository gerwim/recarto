package graph

import (
	"context"
	"fmt"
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

func impactFanout(t testing.TB, callers, repeats int) (*Engine, string) {
	t.Helper()
	e, wt := newTestEngine(t), t.TempDir()
	var src strings.Builder
	src.WriteString("package pay\nfunc Settle() {}\n")
	for i := range callers {
		fmt.Fprintf(&src, "func Update%04d() { %s }\n", i, strings.Repeat("Settle();", repeats))
	}
	for file, code := range map[string]string{
		"a.go":      src.String(),
		"z_test.go": "package pay\nfunc TestSettle(){ Settle() }\n",
	} {
		if err := e.IndexFile(t.Context(), wt, file, []byte(code), 1, int64(len(code))); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	return e, wt
}

func TestImpactLimitsDistinctCallersAndReservesTests(t *testing.T) {
	for _, tc := range []struct{ callers, repeats int }{
		{2, impactRowLimit + 1},
		{impactRowLimit, 1},
		{impactRowLimit + 1, 1},
	} {
		e, wt := impactFanout(t, tc.callers, tc.repeats)
		got, err := e.Impact(t.Context(), wt, "", "Settle", 1)
		if err != nil || len(got.Uses) != min(tc.callers, impactRowLimit) || len(got.Tests) != 1 || got.Tests[0].Symbol != "TestSettle" || got.Truncated != (tc.callers > impactRowLimit) {
			t.Errorf("%d callers, %d repetitions: %d uses, %d tests, truncated=%t, err=%v", tc.callers, tc.repeats, len(got.Uses), len(got.Tests), got.Truncated, err)
		}
	}
}

func TestImpactFollowsStrongerPathAfterWeakDirectHit(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{"run.go": []byte(`package main
func Target() {}
func Adapter() { Target() }
func Runner() {
 Target()
 Adapter()
}
func Launch() { Runner() }
`)})
	// A name collision is a weaker explanation than a resolved path.
	if _, err := e.st.DB.Exec("UPDATE edge_candidates SET confidence=CASE WHEN edge_id IN (SELECT id FROM edges WHERE line=5) THEN .2 ELSE .95 END"); err != nil {
		t.Fatal(err)
	}
	direct, err := e.Impact(t.Context(), wt, "", "Target", 1)
	if err != nil || len(direct.Uses) != 2 || direct.Uses[1].Symbol != "Runner" || direct.Uses[1].Confidence != "low" {
		t.Fatalf("direct: %+v %v", direct.Uses, err)
	}
	got, err := e.Impact(t.Context(), wt, "", "Target", 3)
	if err != nil || len(got.Uses) != 3 || got.Uses[1].Symbol != "Runner" || got.Uses[1].Via != "Adapter" || got.Uses[1].Confidence != "high" || got.Uses[1].Line != 6 || got.Uses[2].Symbol != "Launch" || got.Uses[2].Depth != 3 {
		t.Fatalf("transitive: %+v %v", got.Uses, err)
	}
}

func BenchmarkImpactCallers(b *testing.B) {
	for _, tc := range []struct {
		name             string
		callers, repeats int
	}{
		{"small", 8, 1}, {"duplicates", 8, 100}, {"wide", 1024, 1},
	} {
		b.Run(tc.name, func(b *testing.B) {
			e, wt := impactFanout(b, tc.callers, tc.repeats)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := e.Impact(b.Context(), wt, "", "Settle", 1); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
