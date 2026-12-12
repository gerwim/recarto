package app

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/remotesync"
	"github.com/gerwim/recarto/internal/syncwire"
	"github.com/gerwim/recarto/internal/unixhttptest"
)

// TestSyncIntervalNonGitWorkspaceOnly covers the 1.2.0 crash state: sync fully
// configured, cwd not a git repo — primary syncer nil, workspace syncer set.
// SyncInterval must come from the configured (workspace) syncer, not from a
// dereference of the nil primary.
func TestSyncIntervalNonGitWorkspaceOnly(t *testing.T) {
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	t.Setenv("RECARTO_SYNC_URL", "https://x.invalid")
	t.Setenv("RECARTO_SYNC_KEY", "k")
	t.Setenv("RECARTO_WORKSPACE", "w")
	t.Setenv("RECARTO_SYNC_INTERVAL", "123")
	t.Setenv("RECARTO_REPOS", "")
	t.Setenv("RECARTO_SYNC_REPO", "")

	a, err := Open(Config{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()

	if a.Sync != nil {
		t.Fatal("primary syncer must be nil in a non-git cwd")
	}
	if !a.HasSync() {
		t.Fatal("workspace syncer must make HasSync true")
	}
	if got := a.SyncInterval(); got != 123*time.Second {
		t.Fatalf("SyncInterval = %v, want 123s from RECARTO_SYNC_INTERVAL", got)
	}
}

// TestSyncIntervalUnconfigured: no syncer anywhere → the package default, so a
// caller never needs its own fallback.
func TestSyncIntervalUnconfigured(t *testing.T) {
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	t.Setenv("RECARTO_SYNC_URL", "")
	t.Setenv("RECARTO_SYNC_KEY", "")
	t.Setenv("RECARTO_WORKSPACE", "")
	t.Setenv("RECARTO_REPOS", "")

	a, err := Open(Config{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()

	if a.HasSync() {
		t.Fatal("no syncer should be configured")
	}
	if got := a.SyncInterval(); got != remotesync.DefaultInterval {
		t.Fatalf("SyncInterval = %v, want the default %v", got, remotesync.DefaultInterval)
	}
}

func TestSyncAllFlushesPendingIssuesInNonGitScratchDir(t *testing.T) {
	var hits atomic.Int32
	srvURL := unixhttptest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/issues" && r.Method == http.MethodPost {
			hits.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(syncwire.SubmitIssueResponse{Accepted: true})
			return
		}
		http.NotFound(w, r)
	}))

	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("RECARTO_SYNC_URL", srvURL)
	t.Setenv("RECARTO_SYNC_KEY", "k")
	t.Setenv("RECARTO_SYNC_INTERVAL", "77")
	t.Setenv("RECARTO_WORKSPACE", "")
	t.Setenv("RECARTO_REPOS", "")
	t.Setenv("RECARTO_SYNC_REPO", "")

	b, err := feedback.Open(clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.EnqueueDelivery(context.Background(), srvURL, syncwire.IssueOccurrence{
		OccurrenceID: "occ-app-1", SignalType: "error", Title: "t", Detail: "d", ReportedAt: 100,
	}); err != nil {
		t.Fatal(err)
	}
	_ = b.Close()

	a, err := Open(Config{CWD: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()

	if a.Sync != nil {
		t.Fatal("primary syncer must be nil in a non-git cwd")
	}
	if !a.HasSync() {
		t.Fatal("IssueSync must make HasSync true in a non-git scratch dir")
	}
	if got := a.SyncInterval(); got != 77*time.Second {
		t.Fatalf("SyncInterval = %v, want 77s", got)
	}
	a.SyncAll(context.Background())
	if hits.Load() != 1 {
		t.Fatalf("POST /v1/issues hits = %d, want 1", hits.Load())
	}
}
