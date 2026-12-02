package memory

import (
	"context"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
)

// GuidanceForCode surfaces the high-signal "ship better code" kinds anchored to a
// file/symbol — do_not_repeat (guardrail), decision (rationale) and learning
// (how-it-works knowledge) — and must NOT leak the kinds with their own tiers
// (bug/todo) or preference (recall-only), so the just-in-time read/edit tier
// stays high-precision.
func TestGuidanceForCodeReturnsOnlyGuardrailKinds(t *testing.T) {
	eng := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()
	rel := "internal/agents/handle.go"

	rec := func(k Kind, title string) {
		t.Helper()
		if _, _, _, err := eng.Record(ctx, NewMemory{
			Kind: k, Title: title, Body: title + " body", Source: "cli", Branch: "main",
			Refs: []Ref{{Type: RefFile, Value: rel}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	rec(KindDoNotRepeat, "do not hand-roll the lexer")
	rec(KindDecision, "we chose modernc sqlite")
	rec(KindBug, "off-by-one in cursor")
	rec(KindLearning, "resolve is the bottleneck")
	rec(KindTodo, "split this file")
	rec(KindPreference, "prefer table tests")

	got, err := eng.GuidanceForCode(ctx, "main", []string{rel}, nil)
	if err != nil {
		t.Fatal(err)
	}
	titles := map[string]bool{}
	for _, r := range got {
		titles[r.Title] = true
	}
	if !titles["do not hand-roll the lexer"] {
		t.Errorf("do_not_repeat anchored to the file should surface; got %v", titles)
	}
	if !titles["we chose modernc sqlite"] {
		t.Errorf("decision anchored to the file should surface; got %v", titles)
	}
	if !titles["resolve is the bottleneck"] {
		t.Errorf("learning anchored to the file should surface; got %v", titles)
	}
	if titles["off-by-one in cursor"] || titles["split this file"] || titles["prefer table tests"] {
		t.Errorf("bug/todo/preference must not leak into the guidance tier; got %v", titles)
	}
}

// A symbol-anchored guardrail must surface when that symbol is touched, mirroring
// BugsForCode's symbol path.
func TestGuidanceForCodeMatchesBySymbol(t *testing.T) {
	eng := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()
	if _, _, _, err := eng.Record(ctx, NewMemory{
		Kind: KindDoNotRepeat, Title: "ExecuteAsync must stay allocation-free",
		Body: "hot path", Source: "cli", Branch: "main",
		Refs: []Ref{{Type: RefSymbol, Value: "DefaultRequestExecutor.ExecuteAsync"}},
	}); err != nil {
		t.Fatal(err)
	}
	got, err := eng.GuidanceForCode(ctx, "main", nil, []string{"DefaultRequestExecutor.ExecuteAsync"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Title != "ExecuteAsync must stay allocation-free" {
		t.Fatalf("symbol-anchored guardrail not surfaced; got %v", got)
	}
}

func TestForCodeExcludesCrossFileSymbolMatches(t *testing.T) {
	eng := newTestEngine(t, clock.NewFake(time.UnixMilli(10_000_000)))
	ctx := context.Background()

	kinds := []struct {
		name string
		kind Kind
		fn   func(context.Context, string, []string, []string) ([]*Record, error)
	}{
		{"bugs", KindBug, eng.BugsForCode},
		{"guidance", KindLearning, eng.GuidanceForCode},
		{"todos", KindTodo, eng.TodosForCode},
	}

	for _, tc := range kinds {
		t.Run(tc.name, func(t *testing.T) {
			fileSymID, _, _, err := eng.Record(ctx, NewMemory{
				Kind: tc.kind, Title: tc.name + "-a-only", Body: "anchored to a.go " + tc.name,
				Branch: "main",
				Refs:   []Ref{{Type: RefFile, Value: "a.go"}, {Type: RefSymbol, Value: "New"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			pureSymID, _, _, err := eng.Record(ctx, NewMemory{
				Kind: tc.kind, Title: tc.name + "-pure-sym", Body: "pure symbol " + tc.name,
				Branch: "main",
				Refs:   []Ref{{Type: RefSymbol, Value: "New"}},
			})
			if err != nil {
				t.Fatal(err)
			}

			gotA, err := tc.fn(ctx, "main", []string{"a.go"}, []string{"New"})
			if err != nil {
				t.Fatal(err)
			}
			gotB, err := tc.fn(ctx, "main", []string{"b.go"}, []string{"New"})
			if err != nil {
				t.Fatal(err)
			}
			gotSymOnly, err := tc.fn(ctx, "main", nil, []string{"New"})
			if err != nil {
				t.Fatal(err)
			}

			hasID := func(recs []*Record, id string) bool {
				for _, r := range recs {
					if r.ID == id {
						return true
					}
				}
				return false
			}
			if !hasID(gotA, fileSymID) || !hasID(gotA, pureSymID) {
				t.Fatalf("a.go should match both fileSymID and pureSymID; got %d", len(gotA))
			}
			if hasID(gotB, fileSymID) {
				t.Fatalf("b.go must not match a.go-anchored memory via shared symbol New")
			}
			if !hasID(gotB, pureSymID) {
				t.Fatalf("b.go must still match pure symbol-only memory")
			}
			if !hasID(gotSymOnly, fileSymID) || !hasID(gotSymOnly, pureSymID) {
				t.Fatalf("files=nil symbol lookup should match both memories")
			}
		})
	}
}
