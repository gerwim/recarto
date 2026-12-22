package graph

import "testing"

func TestInlineTestIdentity(t *testing.T) {
	for _, tc := range []struct {
		file   string
		src    string
		target string
		check  string
	}{
		{"src/lib.rs", `fn charge() {}
#[tokio::test]
async fn verifies_charge() { charge(); }`, "charge", "verifies_charge"},
		{"Run.cs", `class Billing {
 public static void Charge() {}
 [Xunit.FactAttribute]
 public void VerifiesCharge() { Charge(); }
}`, "Billing.Charge", "Billing.VerifiesCharge"},
		{"Billing.java", `class Billing {
 void charge() {}
 @Test
 void verifiesCharge() { charge(); }
}`, "Billing.charge", "Billing.verifiesCharge"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			e, wt := indexedWorktree(t, map[string][]byte{tc.file: []byte(tc.src)})
			ctx := t.Context()
			for _, query := range []string{"Which tests cover charge?", tc.check} {
				hits, err := e.Search(ctx, wt, query, "", "", 1)
				if err != nil || len(hits) != 1 || hits[0].QualifiedName != tc.check || ValueTier(hits[0]) != 1 {
					t.Errorf("%s: %+v %v", query, hits, err)
				}
			}
			refs, _, err := e.References(ctx, wt, tc.target, 10)
			if err != nil || len(refs) != 1 || refs[0].From != tc.check || !refs[0].IsTest {
				t.Errorf("references: %+v %v", refs, err)
			}
			result, err := e.TraceCallPath(ctx, wt, tc.target, "callers", 1, 0)
			trace := result.Chains
			if err != nil || len(trace) != 1 || len(trace[0]) != 2 || trace[0][0].IsTest || !trace[0][1].IsTest {
				t.Errorf("trace: %+v %v", trace, err)
			}
			impact, err := e.Impact(ctx, wt, "", tc.target, 1)
			if err != nil || len(impact.Uses) != 0 || len(impact.Tests) != 1 || impact.Tests[0].Symbol != tc.check {
				t.Errorf("impact: %+v %v", impact, err)
			}
		})
	}
}

func TestInlineTestMarkerTracksEdits(t *testing.T) {
	e := newTestEngine(t)
	for _, tc := range []struct {
		attr string
		tier int
	}{
		{"", 0}, {"#[test]\n", 1}, {"#[doc = \"#[test]\"]\n", 0},
	} {
		indexGo(t, e, "lib.rs", tc.attr+"fn payment() {}")
		got, err := e.Search(t.Context(), "/wt", "payment", "", "", 1)
		if err != nil || len(got) != 1 || ValueTier(got[0]) != tc.tier {
			t.Fatalf("%q: got %+v %v, want tier %d", tc.attr, got, err, tc.tier)
		}
	}
}

func TestTestFixtureCoversItsMembersAndTextHits(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{"Billing.cs": []byte(`
[TestFixture]
class ReceiptScenarios {
 public void Verify() {
     // Check the receipt marker token.
 }
}
class Production {
 public void Verify() {}
}
`)})
	hits, err := e.Search(t.Context(), wt, "Verify", "", "", 2)
	if err != nil || len(hits) != 2 || hits[0].QualifiedName != "Production.Verify" || ValueTier(hits[0]) != 0 || ValueTier(hits[1]) != 1 {
		t.Fatalf("fixture method order: %+v %v", hits, err)
	}
	refs, _, err := e.TextReferences(t.Context(), wt, "receipt", 10, false)
	if err != nil || len(refs) != 1 || !refs[0].IsTest || refs[0].From != "ReceiptScenarios.Verify" {
		t.Errorf("fixture text hit: %+v %v", refs, err)
	}
}

func TestZigTestDeclaration(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{"sum.zig": []byte(`
fn sum() void {}
test "checks sum" { sum(); }
`)})
	got, err := e.Impact(t.Context(), wt, "", "sum", 1)
	if err != nil || len(got.Tests) != 1 || len(got.Uses) != 0 || got.Tests[0].Symbol != "checks sum" {
		t.Errorf("test caller %+v, %v", got, err)
	}
}
