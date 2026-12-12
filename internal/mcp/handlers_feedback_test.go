package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/remotesync"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncserver"
	"github.com/gerwim/recarto/internal/version"
)

func TestReportRecartoIssueWritesToFeedbackStore(t *testing.T) {
	a := newTestApp(t, "main") // sets RECARTO_CACHE_DIR; resolves a.Git via fakeGit
	ctx := context.Background()

	out, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
		SignalType: "error",
		Title:      "search_content rejected query param",
		Detail:     "Called search_content with `query`; it errored with unexpected property.",
		Tool:       "search_content",
		Severity:   "medium",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.ID == "" {
		t.Fatal("expected an id")
	}

	// It must NOT land in the per-repo store.
	perRepo, err := a.Engine.List(ctx, memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil {
		t.Fatal(err)
	}
	if len(perRepo) != 0 {
		t.Fatalf("feedback leaked into the per-repo store: %d rows", len(perRepo))
	}

	// It MUST land in the global feedback store.
	b, err := feedback.Open(a.Clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := b.Close(); err != nil {
			t.Error(err)
		}
	})
	recs, err := b.Engine.List(ctx, memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("feedback store rows = %d, want 1", len(recs))
	}
	if st, _ := recs[0].Extra["signal_type"].(string); st != "error" {
		t.Fatalf("signal_type = %q, want error", st)
	}

	// A near-identical second report reinforces rather than duplicating.
	out2, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
		SignalType: "error",
		Title:      "search_content rejected query param",
		Detail:     "Called search_content with `query`; it errored with unexpected property.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !out2.Reinforced || out2.ID != out.ID {
		t.Fatalf("second report = (id=%s reinforced=%v), want reinforce of %s", out2.ID, out2.Reinforced, out.ID)
	}
}

func TestReportRecartoIssueRequiresFields(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	cases := []ReportRecartoIssueInput{
		{Title: "t", Detail: "d"},                        // missing signal_type
		{SignalType: "error", Detail: "d"},               // missing title
		{SignalType: "error", Title: "t"},                // missing detail
		{SignalType: "unknown", Title: "t", Detail: "d"}, // invalid signal_type
	}
	for i, in := range cases {
		if _, err := reportRecartoIssue(ctx, a, in); err == nil {
			t.Errorf("case %d: expected error for invalid input, got nil", i)
		}
	}
}

func openCentralInbox(t *testing.T, dataDir string) (*store.Store, *memory.Engine) {
	t.Helper()
	st, err := store.Open(filepath.Join(dataDir, ".issue-inbox", "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st, memory.New(st, ledger.New(st), clock.NewFake(time.UnixMilli(1_700_000_000_000)))
}

func startSyncServer(t *testing.T, key string) (string, string) {
	t.Helper()
	dataDir := filepath.Join(t.TempDir(), "sync-data")
	srv := syncserver.New(key, dataDir)
	t.Cleanup(func() { _ = srv.Close() })
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(ts.Close)
	return ts.URL, dataDir
}

func TestReportRecartoIssueImmediateDeliveryAndVMDiscard(t *testing.T) {
	clearRecartoEnv(t)
	cacheDir := t.TempDir()
	t.Setenv("RECARTO_CACHE_DIR", cacheDir)
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))

	srvURL, dataDir := startSyncServer(t, "sync-key")
	t.Setenv("RECARTO_SYNC_URL", srvURL)
	t.Setenv("RECARTO_SYNC_KEY", "sync-key")

	a := newTestApp(t, "main")
	// Re-apply cacheDir and sync env because newTestApp resets RECARTO_CACHE_DIR.
	// Allow headroom for first-open SQLite migration under parallel `go test ./...` load.
	t.Setenv("RECARTO_CACHE_DIR", cacheDir)
	t.Setenv("RECARTO_SYNC_URL", srvURL)
	t.Setenv("RECARTO_SYNC_KEY", "sync-key")
	t.Setenv("RECARTO_SYNC_TIMEOUT", "30")
	ctx := context.Background()

	for _, tc := range []struct {
		st     string
		title  string
		detail string
	}{
		{"error", "parser crashes on malformed unicode", "Opening a file with lone UTF-16 surrogates throws an unhandled error."},
		{"quality", "recall ranks stale docs above code", "Querying authentication middleware returns archived migration notes first."},
		{"friction", "flag order breaks subcommand parsing", "Putting --verbose before the subcommand name fails without a hint."},
		{"gap", "missing swift language grammar support", "Indexing an iOS repository skips every .swift file silently."},
	} {
		out, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
			SignalType:   tc.st,
			Title:        tc.title,
			Detail:       tc.detail,
			Tool:         "search_graph",
			Severity:     "medium",
			Repro:        "search_graph(query=" + tc.st + ")",
			SuggestedFix: "fix " + tc.st,
		})
		if err != nil {
			t.Fatalf("type %s: %v", tc.st, err)
		}
		if out.Delivery != "delivered" || out.Warning != "" {
			t.Fatalf("type %s: delivery=%q warning=%q, want delivered with no warning", tc.st, out.Delivery, out.Warning)
		}
	}

	// Simulate VM discard immediately after confirmed calls.
	if err := os.RemoveAll(cacheDir); err != nil {
		t.Fatal(err)
	}

	_, inboxEng := openCentralInbox(t, dataDir)
	central, err := inboxEng.List(ctx, memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil {
		t.Fatal(err)
	}
	if len(central) != 4 {
		t.Fatalf("central reports after VM discard = %d, want 4", len(central))
	}
	for _, rec := range central {
		if rec.Extra["recarto_version"] != version.Version {
			t.Errorf("recarto_version = %v, want %q", rec.Extra["recarto_version"], version.Version)
		}
	}
}

func TestReportRecartoIssueScratchAndMultiRepoCountsOnce(t *testing.T) {
	srvURL, dataDir := startSyncServer(t, "sync-key")
	ctx := context.Background()

	// 1. Pure non-git scratch directory with no served repos.
	clearRecartoEnv(t)
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("RECARTO_SYNC_URL", srvURL)
	t.Setenv("RECARTO_SYNC_KEY", "sync-key")
	t.Setenv("RECARTO_SYNC_TIMEOUT", "30")

	scratchApp, err := app.Open(app.Config{CWD: t.TempDir(), Clock: clock.NewFake(time.UnixMilli(1_700_000_000_000))})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = scratchApp.Close() })

	out, err := reportRecartoIssue(ctx, scratchApp, ReportRecartoIssueInput{
		SignalType: "gap",
		Title:      "scratch dir issue without git identity",
		Detail:     "Reported from a directory with no git repo at all.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Delivery != "delivered" {
		t.Fatalf("scratch dir delivery = %q, want delivered", out.Delivery)
	}

	// 2. Non-git scratch directory serving two repos via RECARTO_REPOS.
	served, _, _ := newServedApp(t)
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))
	t.Setenv("RECARTO_SYNC_URL", srvURL)
	t.Setenv("RECARTO_SYNC_KEY", "sync-key")
	t.Setenv("RECARTO_SYNC_TIMEOUT", "30")
	served.IssueSync, _ = remotesync.NewIssueSyncer(remotesync.ConfigFromEnv())

	outMulti, err := reportRecartoIssue(ctx, served, ReportRecartoIssueInput{
		SignalType: "friction",
		Title:      "multi repo scratch dir report counts once",
		Detail:     "One report call while serving repo1 and repo2 should count once.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if outMulti.Delivery != "delivered" {
		t.Fatalf("multi-repo delivery = %q, want delivered", outMulti.Delivery)
	}

	// Verify local feedback store counted once with both repo refs.
	b, err := feedback.Open(served.Clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	localRec, err := b.Engine.GetByID(ctx, outMulti.ID)
	if err != nil || localRec == nil {
		t.Fatalf("local feedback GetByID: %v", err)
	}
	if localRec.ReinforcementCount != 0 {
		t.Fatalf("local reinforcement_count = %d, want 0 (one call counts once)", localRec.ReinforcementCount)
	}

	// Verify central inbox has both reports, each counted once, and multi-repo carries both sources.
	_, inboxEng := openCentralInbox(t, dataDir)
	central, err := inboxEng.List(ctx, memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil {
		t.Fatal(err)
	}
	if len(central) != 2 {
		t.Fatalf("central reports = %d, want 2", len(central))
	}
	var multiCentral *memory.Record
	for _, rec := range central {
		if rec.Title == "multi repo scratch dir report counts once" {
			multiCentral = rec
		}
	}
	if multiCentral == nil {
		t.Fatal("multi-repo report missing from central inbox")
	}
	if multiCentral.ReinforcementCount != 0 {
		t.Fatalf("central reinforcement_count = %d, want 0", multiCentral.ReinforcementCount)
	}
	refs := map[string]bool{}
	for _, r := range multiCentral.Refs {
		refs[r.Value] = true
	}
	if !refs["repo:repo1"] || !refs["repo:repo2"] {
		t.Fatalf("central multi-repo refs = %+v, want repo:repo1 and repo:repo2", multiCentral.Refs)
	}
}

func TestReportRecartoIssueUnconfirmedBoundedWaitAndRejection(t *testing.T) {
	clearRecartoEnv(t)
	cacheDir := t.TempDir()
	t.Setenv("RECARTO_CONFIG", filepath.Join(t.TempDir(), "config.toml"))

	var mode atomic.Int32 // 0=500, 1=block-until-cancel, 2=422
	entered := make(chan struct{}, 1)
	release := make(chan struct{})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			http.Error(w, "boom", http.StatusInternalServerError)
		case 1:
			select {
			case entered <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
			case <-release:
			}
		case 2:
			http.Error(w, "rejected secret", http.StatusUnprocessableEntity)
		default:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]bool{"accepted": true})
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) })

	a := newTestApp(t, "main")
	t.Setenv("RECARTO_CACHE_DIR", cacheDir)
	t.Setenv("RECARTO_SYNC_URL", srv.URL)
	t.Setenv("RECARTO_SYNC_KEY", "k")

	// 1. Server 500 -> saved locally, unconfirmed, queued in outbox.
	mode.Store(0)
	out500, err := reportRecartoIssue(context.Background(), a, ReportRecartoIssueInput{
		SignalType: "error",
		Title:      "server error delivery case",
		Detail:     "Triggers 500 on sync server.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out500.Delivery != "unconfirmed" || !strings.Contains(strings.ToLower(out500.Warning), "saved locally") {
		t.Fatalf("500 output = %+v, want unconfirmed with saved-locally warning", out500)
	}

	// 2. Bounded wait / cancellation -> saved locally, unconfirmed, queued in outbox.
	mode.Store(1)
	cctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-entered
		cancel()
	}()
	outCancel, err := reportRecartoIssue(cctx, a, ReportRecartoIssueInput{
		SignalType: "quality",
		Title:      "timeout delivery case",
		Detail:     "Blocks until caller context cancels.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if outCancel.Delivery != "unconfirmed" || outCancel.Warning == "" {
		t.Fatalf("cancel output = %+v, want unconfirmed with warning", outCancel)
	}

	// 3. Permanent 422 rejection -> unconfirmed with non-retry warning, NOT left in outbox.
	mode.Store(2)
	out422, err := reportRecartoIssue(context.Background(), a, ReportRecartoIssueInput{
		SignalType: "friction",
		Title:      "permanent rejection case",
		Detail:     "Server rejects with 422.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if out422.Delivery != "unconfirmed" || !strings.Contains(strings.ToLower(out422.Warning), "will not be retried") {
		t.Fatalf("422 output = %+v, want unconfirmed with non-retry warning", out422)
	}

	b, err := feedback.Open(a.Clock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	pending, err := b.PendingDeliveries(context.Background(), srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 2 {
		t.Fatalf("pending deliveries = %d, want 2 (500 + cancel; 422 must be removed)", len(pending))
	}
}

func TestReportRecartoIssueSwitchesNoBackfillRecurrenceAndSecrets(t *testing.T) {
	clearRecartoEnv(t)
	cacheDir := t.TempDir()
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	t.Setenv("RECARTO_CONFIG", cfgPath)

	var hits atomic.Int32
	srvURL, dataDir := startSyncServer(t, "sync-key")
	// Wrap hit-counting check via a separate server for the switch-off phase.
	noHitSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "should not be called", http.StatusInternalServerError)
	}))
	t.Cleanup(noHitSrv.Close)

	a := newTestApp(t, "main")
	a.Git.RepoName = "old-repo"
	t.Setenv("RECARTO_CACHE_DIR", cacheDir)
	t.Setenv("RECARTO_SYNC_TIMEOUT", "30")
	ctx := context.Background()

	// 1. issue-reports=false rejects reporting with zero HTTP calls.
	a.Features = features.Set{features.IssueReports: false, features.Sync: true}
	t.Setenv("RECARTO_SYNC_URL", noHitSrv.URL)
	t.Setenv("RECARTO_SYNC_KEY", "sync-key")
	if _, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
		SignalType: "error", Title: "disabled", Detail: "disabled detail",
	}); err == nil {
		t.Fatal("expected error when issue-reports is disabled")
	}

	// 2. sync=false stays local with zero HTTP calls and records 2 local occurrences from old-repo.
	a.Features = features.Set{features.IssueReports: true, features.Sync: false}
	for i := 0; i < 2; i++ {
		out, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
			SignalType: "error",
			Title:      "backfill guard report title",
			Detail:     "Older local report created before sync was enabled on this machine.",
		})
		if err != nil {
			t.Fatal(err)
		}
		if out.Delivery != "local" {
			t.Fatalf("sync=false delivery = %q, want local", out.Delivery)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("HTTP hits while sync=false = %d, want 0", hits.Load())
	}

	// 3. Secret filtering rejects before local write and makes zero HTTP calls.
	a.Features = features.Set{features.IssueReports: true, features.Sync: true}
	if _, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
		SignalType: "error",
		Title:      "secret leak",
		Detail:     "key ghp_1234567890abcdefghijklmnopqrstuvwxyz leaked",
	}); err == nil {
		t.Fatal("expected secret filter rejection")
	}
	if hits.Load() != 0 {
		t.Fatalf("HTTP hits after secret rejection = %d, want 0", hits.Load())
	}

	// 4. Enable sync pointing at real syncserver and report a matching issue from new-repo.
	//    Locally it reinforces the older report (local count=3, repos=[old-repo, new-repo]),
	//    but centrally only the new occurrence travels (count=1, repos=[new-repo] only).
	t.Setenv("RECARTO_SYNC_URL", srvURL)
	t.Setenv("RECARTO_SYNC_KEY", "sync-key")
	a.Git.RepoName = "new-repo"
	outSynced, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
		SignalType: "error",
		Title:      "backfill guard report title",
		Detail:     "Older local report created before sync was enabled on this machine.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !outSynced.Reinforced || outSynced.Delivery != "delivered" {
		t.Fatalf("outSynced = %+v, want reinforced+delivered", outSynced)
	}

	_, inboxEng := openCentralInbox(t, dataDir)
	central, err := inboxEng.List(ctx, memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil || len(central) != 1 {
		t.Fatalf("central reports = %d (err=%v), want 1", len(central), err)
	}
	if central[0].ReinforcementCount != 0 {
		t.Fatalf("central reinforcement_count = %d, want 0 (older local counts must not backfill)", central[0].ReinforcementCount)
	}
	for _, r := range central[0].Refs {
		if r.Value == "repo:old-repo" {
			t.Fatalf("older local source repo:old-repo backfilled into central inbox: %+v", central[0].Refs)
		}
	}

	// 5. Fix the central report, then report again from the same client (which still
	//    reinforces locally). Server must open a NEW active ID while keeping the fixed
	//    report intact.
	assertRecurrenceAfterFix(t, ctx, a, inboxEng, central[0].ID)
}

func assertRecurrenceAfterFix(t *testing.T, ctx context.Context, a *app.App, inboxEng *memory.Engine, origCentralID string) {
	t.Helper()
	if ok, err := inboxEng.ResolveFeedback(ctx, origCentralID, "fixed in 111aaaa"); err != nil || !ok {
		t.Fatalf("ResolveFeedback = (%v, %v)", ok, err)
	}

	outRecurred, err := reportRecartoIssue(ctx, a, ReportRecartoIssueInput{
		SignalType: "error",
		Title:      "backfill guard report title",
		Detail:     "Older local report created before sync was enabled on this machine.",
	})
	if err != nil {
		t.Fatal(err)
	}
	if !outRecurred.Reinforced || outRecurred.Delivery != "delivered" {
		t.Fatalf("outRecurred = %+v, want locally reinforced + delivered", outRecurred)
	}

	resolvedCentral, err := inboxEng.List(ctx, memory.ListFilter{Kind: memory.KindFeedback, Status: "resolved"})
	if err != nil || len(resolvedCentral) != 1 {
		t.Fatalf("resolved central reports after recurrence = %d (err=%v), want 1", len(resolvedCentral), err)
	}
	origAfter, err := inboxEng.GetByID(ctx, origCentralID)
	if err != nil || origAfter == nil {
		t.Fatalf("GetByID(%s): %v", origCentralID, err)
	}
	if origAfter.Status != "resolved" || origAfter.ReinforcementCount != 0 || origAfter.Extra["resolution_note"] != "fixed in 111aaaa" {
		t.Fatalf("fixed central report mutated: status=%s count=%d note=%v", origAfter.Status, origAfter.ReinforcementCount, origAfter.Extra["resolution_note"])
	}
	openCentral, err := inboxEng.List(ctx, memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil || len(openCentral) != 1 || openCentral[0].ID == origCentralID {
		t.Fatalf("open central reports = %+v (err=%v), want 1 new ID != %s", openCentral, err, origCentralID)
	}
}
