package memory

import (
	"context"
	"strings"
	"testing"
)

// fakeResolver returns the refs whose Value is in the dangling set.
type fakeResolver struct {
	dangling map[string]bool
	hashes   map[string]string
	symFiles map[string][]string
}

func (f fakeResolver) Dangling(_ context.Context, _ string, refs []Ref) ([]Ref, error) {
	var out []Ref
	for _, r := range refs {
		if f.dangling[r.Value] {
			out = append(out, r)
		}
	}
	return out, nil
}

func (f fakeResolver) ResolveRefs(_ context.Context, _ string, refs []Ref) ([]ResolvedRef, bool, error) {
	out := make([]ResolvedRef, 0, len(refs))
	for _, r := range refs {
		if r.Type != RefFile && r.Type != RefSymbol {
			continue
		}
		if f.dangling[r.Value] {
			out = append(out, ResolvedRef{Ref: r, Present: false})
			continue
		}
		out = append(out, ResolvedRef{
			Ref:     r,
			Present: true,
			Hash:    f.hashes[r.Value],
			Files:   f.symFiles[r.Value],
		})
	}
	return out, true, nil
}

func TestCodeRefsOfFiltersTags(t *testing.T) {
	refs := []Ref{
		{Type: RefFile, Value: "a.go"},
		{Type: RefTag, Value: "perf"},
		{Type: RefSymbol, Value: "Foo"},
	}
	got := codeRefsOf(refs)
	if len(got) != 2 {
		t.Fatalf("want 2 code refs, got %d: %v", len(got), got)
	}
}

func TestCaveatFormat(t *testing.T) {
	r := RecallResult{
		Record:       &Record{Branch: "feat/x"},
		DanglingRefs: []Ref{{Type: RefFile, Value: "internal/foo.go"}},
	}
	c := r.Caveat()
	if c == "" || !strings.Contains(c, "feat/x") || !strings.Contains(c, "internal/foo.go") {
		t.Fatalf("unexpected caveat: %q", c)
	}
	empty := RecallResult{Record: &Record{}}
	if empty.Caveat() != "" {
		t.Fatalf("want empty caveat for no dangling refs, got %q", empty.Caveat())
	}
}

func TestDisputeCaveatAndPriority(t *testing.T) {
	t.Setenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD", "2")
	unpinned := RecallResult{
		Record: &Record{
			ActiveDisputeCount: 1,
			DisputeReason:      "stale flag",
		},
	}
	if got := unpinned.Caveat(); got != "⚠ disputed (1/2): stale flag" {
		t.Fatalf("unpinned caveat = %q", got)
	}

	pinned := RecallResult{
		Record: &Record{
			Pinned:             true,
			ActiveDisputeCount: 3,
			DisputeReason:      "needs review",
		},
	}
	if got := pinned.Caveat(); got != "⚠ pinned memory disputed (3 sessions): needs review" {
		t.Fatalf("pinned caveat = %q", got)
	}

	// Dangling code refs take priority over active disputes.
	both := RecallResult{
		Record: &Record{
			Branch:             "main",
			ActiveDisputeCount: 1,
			DisputeReason:      "stale",
		},
		DanglingRefs: []Ref{{Type: RefFile, Value: "missing.go"}},
		DriftedRefs:  []Ref{{Type: RefSymbol, Value: "Foo"}},
	}
	if got := both.Caveat(); !strings.Contains(got, "references code not present") {
		t.Fatalf("expected dangling ref priority, got %q", got)
	}

	// Active dispute takes priority over anchor drift.
	disputeOverDrift := RecallResult{
		Record: &Record{
			ActiveDisputeCount: 1,
			DisputeReason:      "stale",
		},
		DriftedRefs: []Ref{{Type: RefSymbol, Value: "Foo"}},
	}
	if got := disputeOverDrift.Caveat(); got != "⚠ disputed (1/2): stale" {
		t.Fatalf("expected dispute priority over drift, got %q", got)
	}

	// Drift caveat surfaces when neither dangling nor disputed.
	driftOnly := RecallResult{
		Record:      &Record{},
		DriftedRefs: []Ref{{Type: RefSymbol, Value: "Foo"}, {Type: RefFile, Value: "bar.go"}},
	}
	wantDrift := "⚠ anchored code changed since last verified: Foo, bar.go — verify and call rate_memory"
	if got := driftOnly.Caveat(); got != wantDrift {
		t.Fatalf("drift caveat = %q, want %q", got, wantDrift)
	}
}

func TestEvaluateRefsSymbolOverFileRule(t *testing.T) {
	resolved := []ResolvedRef{
		{Ref: Ref{Type: RefFile, Value: "a.go", AnchorHash: "f1"}, Present: true, Hash: "f2"},
		{Ref: Ref{Type: RefSymbol, Value: "Foo", AnchorHash: "s1"}, Present: true, Hash: "s1", Files: []string{"a.go"}},
	}
	dangling, drifted := evaluateRefs(resolved)
	if len(dangling) != 0 || len(drifted) != 0 {
		t.Fatalf("expected file drift ignored when symbol in same file is anchored; dangling=%v drifted=%v", dangling, drifted)
	}

	// Symbol itself drifting triggers drift even when file is also anchored.
	resolved[1].Hash = "s2"
	_, drifted = evaluateRefs(resolved)
	if len(drifted) != 1 || drifted[0].Value != "Foo" {
		t.Fatalf("expected Foo to drift, got %v", drifted)
	}
}
