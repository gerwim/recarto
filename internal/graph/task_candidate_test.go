package graph

import (
	"context"
	"errors"
	"testing"
)

func TestTaskCandidatesNeedIndependentSupport(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "cache.go", "package store\nfunc ClearCache() {}\n")
	indexGo(t, e, "storage.rs", "pub fn clear_cache() {}\n")
	indexGo(t, e, "storage.ts", "export function clearCache() {}\n")
	indexGo(t, e, "other.py", "def measure_fuel_consumption():\n    pass\n")
	indexGo(t, e, "testdata/f.go", "package fixture\nfunc ClearTheCache() {}\n")
	indexGo(t, e, "cache_test.go", "package store\nfunc TestClearCache() {}\n")
	names := []string{"ClearCache", "clear_cache", "clearCache", "measure_fuel_consumption", "ClearTheCache", "TestClearCache"}
	for _, mode := range []string{"0", "fast", "1"} {
		t.Setenv("RECARTO_SEMANTIC", mode)
		hits, err := e.TaskCandidates(t.Context(), "/wt", "How is the cache cleared?", names)
		if err != nil || len(hits) != 5 {
			t.Fatalf("mode %s: %v, %v", mode, qualNames(hits), err)
		}
		for _, h := range hits {
			want := h.Path == "cache.go" || h.Path == "storage.rs" || h.Path == "storage.ts"
			if (h.Score > 0) != want {
				t.Errorf("mode %s: %s (%s) scored %f, want support %v", mode, h.Name, h.Path, h.Score, want)
			}
		}
	}
}

func TestTaskCandidatesCheckOwnership(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	indexGo(t, e, "store.go", "package store\nfunc ReadEntry() {}\n")
	hits, err := e.TaskCandidates(ctx, "/wt", "reading store entries", []string{"ReadEntry"})
	if err != nil || len(hits) != 1 {
		t.Fatalf("%v %v", hits, err)
	}
	h := conceptHit{result: hits[0]}
	if ok, err := e.describeCandidate(ctx, "/other", &h); err != nil || ok {
		t.Fatalf("wrong worktree: %v, %v", ok, err)
	}
	h.result.fileHash = "outdated"
	if ok, err := e.describeCandidate(ctx, "/wt", &h); err != nil || ok {
		t.Fatalf("wrong revision: %v, %v", ok, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := e.TaskCandidates(cancelled, "/wt", "reading store entries", []string{"ReadEntry"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
}
