package agents

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/syncwire"
	"github.com/gerwim/recarto/internal/unixhttptest"
)

func TestHooksFlushPendingIssuesPushOnly(t *testing.T) {
	var postCount, otherCount atomic.Int32
	srvURL := unixhttptest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/issues" && r.Method == http.MethodPost {
			postCount.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(syncwire.SubmitIssueResponse{Accepted: true})
			return
		}
		otherCount.Add(1)
		http.NotFound(w, r)
	}))

	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("RECARTO_SYNC_URL", srvURL)
	t.Setenv("RECARTO_SYNC_KEY", "k")
	t.Setenv("RECARTO_WORKSPACE", "")
	t.Setenv("RECARTO_REPOS", "")
	t.Setenv("RECARTO_SYNC_REPO", "")

	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))
	a, err := app.Open(app.Config{CWD: t.TempDir(), Clock: clk})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = a.Close() })
	ctx := context.Background()

	enqueue := func(id string) {
		t.Helper()
		b, err := feedback.Open(clk)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = b.Close() }()
		if err := b.EnqueueDelivery(ctx, srvURL, syncwire.IssueOccurrence{
			OccurrenceID: id, SignalType: "error", Title: "hook retry", Detail: "detail", ReportedAt: 100,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// SessionStart flushes pending issues.
	enqueue("occ-hook-start")
	sessionStartUpkeep(ctx, a, a.AllRepos())
	if postCount.Load() != 1 {
		t.Fatalf("after SessionStart upkeep: POST /v1/issues = %d, want 1", postCount.Load())
	}

	// Stop flushes pending issues.
	enqueue("occ-hook-stop")
	pushStopSync(ctx, a)
	if postCount.Load() != 2 {
		t.Fatalf("after Stop sync: POST /v1/issues = %d, want 2", postCount.Load())
	}
	if otherCount.Load() != 0 {
		t.Fatalf("unexpected non-POST /v1/issues requests: %d", otherCount.Load())
	}
}
