package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/memory"
)

func TestMemoryShowRendersMarkdown(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind:   memory.KindDecision,
		Title:  "sqlite is source of truth",
		Body:   "markdown is render-only so it cannot drift",
		Branch: "main",
	}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Memory(ctx, a, &buf, []string{"show"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "# Recarto Memory — repo") {
		t.Errorf("missing export header:\n%s", out)
	}
	if !strings.Contains(out, "## Decisions") || !strings.Contains(out, "sqlite is source of truth") {
		t.Errorf("decision not rendered:\n%s", out)
	}
}

func TestMemoryRequiresShow(t *testing.T) {
	a := newTestApp(t, "main")
	if err := Memory(context.Background(), a, &bytes.Buffer{}, nil); err == nil {
		t.Error("expected error without a subcommand")
	}
}

// TestMemoryShowBranchFilter pins the --branch flag → ListFilter.Branch wiring at
// the CLI level: a branch-scoped show excludes other branches' memories.
func TestMemoryShowBranchFilter(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	rec := func(branch, title, body string) {
		t.Helper()
		if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
			Kind: memory.KindDecision, Title: title, Body: body, Branch: branch}); err != nil {
			t.Fatal(err)
		}
	}
	rec("main", "main only decision", "decision recorded on the main branch")
	rec("feature", "feature only decision", "decision recorded on the feature branch")

	var buf bytes.Buffer
	if err := Memory(ctx, a, &buf, []string{"show", "--branch", "feature"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "feature only decision") {
		t.Errorf("--branch feature should include the feature record:\n%s", out)
	}
	if strings.Contains(out, "main only decision") {
		t.Errorf("--branch feature should exclude the main record:\n%s", out)
	}
}

func TestMemoryRateAndDisputed(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()

	id1, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "cli rate target", Body: "unique cli rate body", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	pinID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindPreference, Title: "pinned target", Body: "unique pinned body", Branch: "main", Pinned: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	origHostname := osHostname
	t.Cleanup(func() { osHostname = origHostname })

	// Hostname error must propagate without fallback.
	osHostname = func() (string, error) { return "", errors.New("no hostname") }
	if err := Memory(ctx, a, &bytes.Buffer{}, []string{"rate", id1, "verified"}); err == nil {
		t.Fatal("expected error when osHostname fails")
	}

	osHostname = func() (string, error) { return "test-host", nil }
	var buf bytes.Buffer
	if err := Memory(ctx, a, &buf, []string{"rate", "--reason", "stale doc", id1, "outdated"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "disputed (1/2)") {
		t.Fatalf("unexpected rate output: %q", buf.String())
	}

	// Same host/day repeat is unchanged.
	buf.Reset()
	if err := Memory(ctx, a, &buf, []string{"rate", id1, "outdated", "--reason", "stale doc"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "unchanged") {
		t.Fatalf("expected unchanged on repeat, got %q", buf.String())
	}

	// Dispute pinned memory too.
	buf.Reset()
	if err := Memory(ctx, a, &buf, []string{"rate", pinID, "incorrect", "--reason", "wrong port"}); err != nil {
		t.Fatal(err)
	}

	// `recarto memory disputed` lists both active disputed memories including pinned.
	buf.Reset()
	if err := Memory(ctx, a, &buf, []string{"disputed"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, id1) || !strings.Contains(out, pinID) || !strings.Contains(out, "[pinned]") {
		t.Fatalf("disputed output missing expected entries:\n%s", out)
	}
}

func TestCLIMemoryDisputedIncludeDriftedAndRateVerify(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	wt := a.Git.Worktree

	origHostname := osHostname
	t.Cleanup(func() { osHostname = origHostname })
	osHostname = func() (string, error) { return "test-host", nil }

	src1 := []byte("package p\nfunc DriftTarget() int { return 1 }\n")
	if err := a.Graph.IndexFile(ctx, wt, "d.go", src1, 1, int64(len(src1))); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Remember(ctx, a, &buf, []string{
		"learning",
		"--title", "DriftTarget behavior",
		"--files", "d.go",
		"--symbols", "DriftTarget",
		"--body", "DriftTarget returns 1",
	}); err != nil {
		t.Fatal(err)
	}
	fields := strings.Fields(buf.String())
	driftedID := fields[len(fields)-1]

	disputedID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "Disputed only", Body: "unique disputed only body", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Engine.Rate(ctx, memory.RateInput{
		ID: disputedID, SessionID: "s1", Verdict: memory.VerdictOutdated, Reason: "old",
	}); err != nil {
		t.Fatal(err)
	}

	// Edit DriftTarget so driftedID drifts.
	src2 := []byte("package p\nfunc DriftTarget() int { return 2 }\n")
	if err := a.Graph.ReindexFileIncremental(ctx, wt, "d.go", src2, 2, int64(len(src2))); err != nil {
		t.Fatal(err)
	}

	// Without --include-drifted: only disputedID appears.
	buf.Reset()
	if err := Memory(ctx, a, &buf, []string{"disputed"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), driftedID) || !strings.Contains(buf.String(), disputedID) {
		t.Fatalf("disputed without --include-drifted = %q", buf.String())
	}

	// With --include-drifted: both appear with IDs, drifted refs, and vote/dispute counts.
	buf.Reset()
	if err := Memory(ctx, a, &buf, []string{"disputed", "--include-drifted"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, disputedID) || !strings.Contains(out, driftedID) ||
		!strings.Contains(out, "drifted: DriftTarget") || !strings.Contains(out, "votes +") {
		t.Fatalf("disputed --include-drifted = %q", out)
	}

	// `recarto memory rate <id> verified` refreshes hash and removes from --include-drifted.
	buf.Reset()
	if err := Memory(ctx, a, &buf, []string{"rate", driftedID, "verified"}); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	if err := Memory(ctx, a, &buf, []string{"disputed", "--include-drifted"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(buf.String(), driftedID) {
		t.Fatalf("verified memory still listed as drifted:\n%s", buf.String())
	}
}

func TestCLIMemoryRateShortIDAndAmbiguity(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()

	origHostname := osHostname
	t.Cleanup(func() { osHostname = origHostname })
	osHostname = func() (string, error) { return "test-host", nil }

	id, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "cli short rate", Body: "rate by suffix", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	short := id[len(id)-8:]
	if err := Memory(ctx, a, &buf, []string{"rate", "[" + short + "]", "verified"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), id+": verified") {
		t.Fatalf("rate short id output = %q, want %s: verified", buf.String(), id)
	}

	amb1 := "019f2cd8-0001-7abf-90ea-b1fe55667788"
	amb2 := "019f2cd8-0002-7abf-90ea-b1fe55667788"
	for _, aid := range []string{amb1, amb2} {
		if _, err := a.Store.DB.ExecContext(ctx,
			`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
			 VALUES (?, 'learning', 'amb', 'amb body', 'cli', 'active', 1000, 1000)`, aid); err != nil {
			t.Fatal(err)
		}
	}
	err = Memory(ctx, a, &bytes.Buffer{}, []string{"rate", "55667788", "verified"})
	if err == nil || !strings.Contains(err.Error(), amb1) || !strings.Contains(err.Error(), amb2) {
		t.Fatalf("expected ambiguity error naming both candidates, got %v", err)
	}
	for _, aid := range []string{amb1, amb2} {
		if r, _ := a.Engine.GetByID(ctx, aid); r.UpvoteCount != 0 {
			t.Fatalf("ambiguous rate modified %s", aid)
		}
	}
}
