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
