package cli

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/syncwire"
	"github.com/gerwim/recarto/internal/unixhttptest"
)

func TestSyncFlushesPendingIssuesAndRespectsPullOnly(t *testing.T) {
	var hits atomic.Int32
	srvURL := unixhttptest.Serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/issues" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		hits.Add(1)
		var rd = r.Body
		if r.Header.Get("Content-Encoding") == "gzip" {
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			defer func() { _ = gz.Close() }()
			rd = gz
		}
		var occ syncwire.IssueOccurrence
		if err := json.NewDecoder(rd).Decode(&occ); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if occ.OccurrenceID == "occ-reject" {
			http.Error(w, "rejected", http.StatusUnprocessableEntity)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(syncwire.SubmitIssueResponse{Accepted: true})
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

	b, err := feedback.Open(clk)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.EnqueueDelivery(ctx, srvURL, syncwire.IssueOccurrence{
		OccurrenceID: "occ-reject", SignalType: "error", Title: "bad", Detail: "d", ReportedAt: 100,
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.EnqueueDelivery(ctx, srvURL, syncwire.IssueOccurrence{
		OccurrenceID: "occ-ok", SignalType: "gap", Title: "good", Detail: "d", ReportedAt: 200,
	}); err != nil {
		t.Fatal(err)
	}
	_ = b.Close()

	// --pull must NOT touch issues.
	var out bytes.Buffer
	if err := Sync(ctx, a, &out, []string{"--pull"}); err != nil {
		t.Fatalf("sync --pull: %v", err)
	}
	if hits.Load() != 0 {
		t.Fatalf("sync --pull hit server %d times, want 0", hits.Load())
	}

	// --push in non-git scratch dir delivers occ-ok, drops occ-reject, reports partial progress + error.
	out.Reset()
	err = Sync(ctx, a, &out, []string{"--push"})
	if err == nil {
		t.Fatal("expected error surfacing rejected occurrence")
	}
	if !strings.Contains(out.String(), "issues push: 1 delivered") {
		t.Fatalf("expected partial progress output, got:\n%s", out.String())
	}

	// Subsequent default `recarto sync` succeeds with 0 remaining.
	out.Reset()
	if err := Sync(ctx, a, &out, nil); err != nil {
		t.Fatalf("second sync: %v", err)
	}
	if !strings.Contains(out.String(), "issues push: ok (0 delivered)") {
		t.Fatalf("expected clean issues push output, got:\n%s", out.String())
	}
}
