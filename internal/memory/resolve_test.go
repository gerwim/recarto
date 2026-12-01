package memory

import (
	"context"
	"strings"
	"testing"
)

// fakeResolver returns the refs whose Value is in the dangling set.
type fakeResolver struct{ dangling map[string]bool }

func (f fakeResolver) Dangling(_ context.Context, _ string, refs []Ref) ([]Ref, error) {
	var out []Ref
	for _, r := range refs {
		if f.dangling[r.Value] {
			out = append(out, r)
		}
	}
	return out, nil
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
	}
	if got := both.Caveat(); !strings.Contains(got, "references code not present") {
		t.Fatalf("expected dangling ref priority, got %q", got)
	}
}
