package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/memory"
)

func TestStatusReportsIdentityCountsAndLedger(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	if _, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Body: "use wal mode for cross process writers"}); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Status(ctx, a, &buf); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"branch:   main", "learning", "total", "memories_recorded", "repeated_augments_blocked"} {
		if !strings.Contains(out, want) {
			t.Errorf("status output missing %q:\n%s", want, out)
		}
	}
	// The recorded memory must be reflected in the printed counter value, not
	// just the label (guards against Record ceasing to bump the ledger).
	if !regexp.MustCompile(`memories_recorded\s+[1-9]`).MatchString(out) {
		t.Errorf("memories_recorded counter not > 0 in:\n%s", out)
	}
}

func TestStatusShowsCompactionState(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	var buf bytes.Buffer
	if err := Status(ctx, a, &buf); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"epoch", "archived", "live tokens", "compactions"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("status missing %q:\n%s", want, buf.String())
		}
	}
}

// TestStatusShowsStoreAndWorktrees: status names the store with its size and
// counts the worktrees it indexes.
func TestStatusShowsStoreAndWorktrees(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "a.go"), []byte("package p\nfunc A(){}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, wt := range []string{"/wtA", "/wtB"} {
		if err := a.Graph.Reconcile(ctx, wt, graph.FSSource{Root: src}); err != nil {
			t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	if err := Status(ctx, a, &buf); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(a.Store.Path())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"graph:    2 worktree(s) indexed",
		"store:    " + a.Store.Path() + " (" + sizeText(fi.Size()) + ")",
	} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("status missing %q:\n%s", want, buf.String())
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestStatusCapturesCountersBeforeWriting(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := t.Context()
	if err := a.Ledger.IncrBatch(ctx, "lifetime", map[string]int64{"graph_queries": 7, "graph_tokens_saved": 391, "reads": 11}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	updated := false
	w := writerFunc(func(p []byte) (int, error) {
		if bytes.Contains(p, []byte("ledger (lifetime)")) && !updated {
			updated = true
			if err := a.Ledger.Incr(ctx, "lifetime", "reads", 10); err != nil {
				return 0, err
			}
		}
		return out.Write(p)
	})
	if err := Status(ctx, a, w); err != nil {
		t.Fatal(err)
	}
	if !updated {
		t.Fatal("did not exercise interleaved update")
	}
	for _, pattern := range []string{`(?m)^  reads\s+11$`, `graph_queries\s+7`, `graph_tokens_saved\s+391`, `estimate`} {
		if !regexp.MustCompile(pattern).Match(out.Bytes()) {
			t.Errorf("missing %s", pattern)
		}
	}
}

func TestStatusPropagatesOutputErrors(t *testing.T) {
	a := newTestApp(t, "main")
	if err := Status(t.Context(), a, writerFunc(func(p []byte) (int, error) {
		if bytes.Contains(p, []byte("sync:")) {
			return 0, io.ErrClosedPipe
		}
		return len(p), nil
	})); !errors.Is(err, io.ErrClosedPipe) {
		t.Errorf("lost output error: %v", err)
	}
}
