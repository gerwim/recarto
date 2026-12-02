package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/memory"
)

func TestCompactForceReports(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	var buf bytes.Buffer
	if err := Compact(ctx, a, &buf, []string{"--force"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{"epoch", "archived:", "deduped:", "live tokens:"} {
		if !strings.Contains(out, want) {
			t.Errorf("compact output missing %q:\n%s", want, out)
		}
	}
}

func TestCompactDryRunPrefixed(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	var buf bytes.Buffer
	if err := Compact(ctx, a, &buf, []string{"--force", "--dry-run"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), "[dry-run]") {
		t.Errorf("dry-run output should be prefixed:\n%s", buf.String())
	}
}

func TestCompactClustersOutputAndReadOnly(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()

	id1, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "WAL mode", Body: "Configure SQLite WAL busy_timeout for concurrent writers",
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "internal/store/store.go"}}, Branch: "main", Pinned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	id2, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "Busy timeout", Body: "Completely different text about sqlite connection pooling",
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "internal/store/store.go"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Engine.Rate(ctx, memory.RateInput{ID: id1, SessionID: "s1", Verdict: memory.VerdictVerified}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Engine.Rate(ctx, memory.RateInput{ID: id2, SessionID: "s2", Verdict: memory.VerdictNoisy, Reason: "verbose"}); err != nil {
		t.Fatal(err)
	}

	// Seed a dead worktree row in graph_meta to verify --clusters never prunes worktrees or advances compact_activity_epoch.
	if _, err := a.Store.DB.ExecContext(ctx, `INSERT OR REPLACE INTO meta(key, value) VALUES ('compact_activity_epoch', '42')`); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := Compact(ctx, a, &buf, []string{"--clusters", "--force", "--vacuum", "--min-sim", "0.75"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	for _, want := range []string{
		"Found 1 merge-candidate cluster(s):",
		"Cluster 1 [learning, branch: main]",
		"shared refs: file:internal/store/store.go",
		id1, ids.Short(id1), `"WAL mode"`,
		id2, ids.Short(id2), `"Busy timeout"`,
		"votes +1/-0/~0",
		"votes +0/-0/~1",
		"disputes 0",
		"[pinned]",
		"max_sim:",
		"Consolidate a cluster with record_memory(supersedes_ids=[...]).",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("cluster output missing %q:\n%s", want, out)
		}
	}

	// Store must remain completely unmodified.
	var epoch string
	if err := a.Store.DB.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='compact_activity_epoch'`).Scan(&epoch); err != nil {
		t.Fatal(err)
	}
	if epoch != "42" {
		t.Fatalf("compact_activity_epoch = %q, want 42 (unmodified)", epoch)
	}
	var vecCount int
	if err := a.Store.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM memory_vectors`).Scan(&vecCount); err != nil {
		t.Fatal(err)
	}
	if vecCount != 0 {
		t.Fatalf("memory_vectors count = %d, want 0 (read-only)", vecCount)
	}
}

func TestCompactClustersMinSimValidationAndSemanticOffFallback(t *testing.T) {
	ctx := context.Background()

	// Invalid --min-sim values are rejected.
	a := newTestApp(t, "main")
	for _, bad := range []string{"0", "-0.5", "1.01", "NaN"} {
		var buf bytes.Buffer
		if err := Compact(ctx, a, &buf, []string{"--clusters", "--min-sim", bad}); err == nil {
			t.Errorf("expected error for --min-sim=%s", bad)
		}
	}

	// RECARTO_SEMANTIC=0 falls back to shared-ref clustering with a one-line note.
	t.Setenv("RECARTO_SEMANTIC", "0")
	aNoSem := newTestApp(t, "main")
	_, _, _, _ = aNoSem.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "D1", Body: "Alpha",
		Refs: []memory.Ref{{Type: memory.RefSymbol, Value: "Store.Open"}}, Branch: "main",
	})
	_, _, _, _ = aNoSem.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "D2", Body: "Beta",
		Refs: []memory.Ref{{Type: memory.RefSymbol, Value: "Store.Open"}}, Branch: "main",
	})
	var buf bytes.Buffer
	if err := Compact(ctx, aNoSem, &buf, []string{"--clusters"}); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "semantic-recall is off") || !strings.Contains(out, "shared refs: symbol:Store.Open") {
		t.Fatalf("unexpected semantic-off output:\n%s", out)
	}

	// Config-off (semantic-recall = false) also falls back gracefully.
	t.Setenv("RECARTO_SEMANTIC", "")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(cfgPath, []byte("semantic-recall = false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RECARTO_CONFIG", cfgPath)
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	aCfgOff, err := app.Open(app.Config{
		CWD:    "/repo",
		Runner: fakeGit{branch: "main"},
		Clock:  clock.NewFake(time.UnixMilli(1_700_000_000_000)),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = aCfgOff.Close() })
	var buf2 bytes.Buffer
	if err := Compact(ctx, aCfgOff, &buf2, []string{"--clusters"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf2.String(), "semantic-recall is off") {
		t.Fatalf("expected semantic-off note with config off, got:\n%s", buf2.String())
	}
}
