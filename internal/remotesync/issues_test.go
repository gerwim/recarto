package remotesync

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/syncwire"
)

func decodeIssueReq(r *http.Request) (syncwire.IssueOccurrence, error) {
	var occ syncwire.IssueOccurrence
	var rd = r.Body
	if r.Header.Get("Content-Encoding") == "gzip" {
		gz, err := gzip.NewReader(r.Body)
		if err != nil {
			return occ, err
		}
		defer func() { _ = gz.Close() }()
		rd = gz
	}
	err := json.NewDecoder(rd).Decode(&occ)
	return occ, err
}

func TestIssueSyncerDeliverTimeoutAndHeadOfLineRejection(t *testing.T) {
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	ctx := context.Background()
	clk := clock.NewFake(time.UnixMilli(1_700_000_000_000))

	b, err := feedback.Open(clk)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })

	var mu sync.Mutex
	var statusByID = map[string]int{}
	var received []string
	var blockCh chan struct{}
	var enteredCh chan struct{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/issues" || r.Method != http.MethodPost {
			http.NotFound(w, r)
			return
		}
		occ, err := decodeIssueReq(r)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		code := statusByID[occ.OccurrenceID]
		bCh := blockCh
		eCh := enteredCh
		mu.Unlock()

		if bCh != nil {
			select {
			case eCh <- struct{}{}:
			default:
			}
			select {
			case <-r.Context().Done():
				return
			case <-bCh:
			}
		}

		mu.Lock()
		received = append(received, occ.OccurrenceID)
		mu.Unlock()

		if code != 0 && code != http.StatusOK {
			http.Error(w, "status error", code)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(syncwire.SubmitIssueResponse{Accepted: true})
	}))
	t.Cleanup(srv.Close)

	syncer, ok := NewIssueSyncer(Config{URL: srv.URL, Key: "k", Timeout: 5 * time.Second})
	if !ok {
		t.Fatal("expected IssueSyncer to be enabled")
	}

	// Verify Deliver sets a request context deadline even when called with context.Background().
	var sawClientDeadline bool
	baseRT := http.DefaultTransport
	syncer.client.HTTP.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if _, hasDeadline := req.Context().Deadline(); hasDeadline {
			sawClientDeadline = true
		}
		return baseRT.RoundTrip(req)
	})
	if delivered, err := syncer.Deliver(ctx, b, syncwire.IssueOccurrence{
		OccurrenceID: "occ-deadline-check", SignalType: "error", Title: "deadline", Detail: "check", ReportedAt: 10,
	}); !delivered || err != nil {
		t.Fatalf("deadline check Deliver = (%v, %v), want (true, nil)", delivered, err)
	}
	if !sawClientDeadline {
		t.Fatal("Deliver did not set a context deadline on outbound request for context.Background()")
	}
	syncer.client.HTTP.Transport = nil

	// 1. Channel-triggered deadline timeout leaves occurrence queued and unconfirmed.
	mu.Lock()
	blockCh = make(chan struct{})
	enteredCh = make(chan struct{}, 1)
	mu.Unlock()

	origDeadline := syncer.deadline
	syncer.deadline = func(parent context.Context) (context.Context, context.CancelFunc) {
		cctx, cancel := context.WithCancel(parent)
		go func() {
			<-enteredCh
			cancel()
		}()
		return cctx, cancel
	}
	occTimeout := syncwire.IssueOccurrence{OccurrenceID: "occ-timeout", SignalType: "error", Title: "t1", Detail: "d1", ReportedAt: 100}
	delivered, err := syncer.Deliver(ctx, b, occTimeout)
	if delivered || err == nil {
		t.Fatalf("timeout Deliver = (%v, %v), want (false, err)", delivered, err)
	}
	if IsPermanentRejection(err) {
		t.Fatalf("timeout error must not be treated as permanent rejection: %v", err)
	}
	syncer.deadline = origDeadline
	mu.Lock()
	close(blockCh)
	blockCh = nil
	mu.Unlock()

	// 2. Permanent 422 rejection during Deliver drops the item from the outbox.
	mu.Lock()
	statusByID["occ-422-direct"] = http.StatusUnprocessableEntity
	mu.Unlock()
	delivered, err = syncer.Deliver(ctx, b, syncwire.IssueOccurrence{
		OccurrenceID: "occ-422-direct", SignalType: "error", Title: "bad", Detail: "d", ReportedAt: 150,
	})
	if delivered || !IsPermanentRejection(err) {
		t.Fatalf("422 Deliver = (%v, %v), want (false, permanent rejection)", delivered, err)
	}

	// 3. Head-of-line rejection in FlushPending: 400/413/422 head items are dropped
	//    and surfaced as errors, while valid items behind them still deliver.
	if err := b.EnqueueDelivery(ctx, srv.URL, syncwire.IssueOccurrence{
		OccurrenceID: "occ-head-422", SignalType: "error", Title: "bad-head", Detail: "d", ReportedAt: 50,
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.EnqueueDelivery(ctx, srv.URL, syncwire.IssueOccurrence{
		OccurrenceID: "occ-tail-ok", SignalType: "gap", Title: "good-tail", Detail: "d", ReportedAt: 200,
	}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	statusByID["occ-head-422"] = http.StatusUnprocessableEntity
	mu.Unlock()

	n, ferr := syncer.FlushPending(ctx)
	if n != 2 {
		t.Fatalf("FlushPending delivered = %d, want 2 (occ-timeout + occ-tail-ok)", n)
	}
	if !IsPermanentRejection(ferr) {
		t.Fatalf("FlushPending err = %v, want permanent rejection surfaced", ferr)
	}
	rem, err := b.PendingDeliveries(ctx, srv.URL)
	if err != nil || len(rem) != 0 {
		t.Fatalf("remaining pending after flush = %+v (err=%v), want empty", rem, err)
	}

	// 4. Transient 500 stops flush and retains queued items.
	for _, occ := range []syncwire.IssueOccurrence{
		{OccurrenceID: "occ-500-a", SignalType: "error", Title: "a", Detail: "d", ReportedAt: 300},
		{OccurrenceID: "occ-500-b", SignalType: "error", Title: "b", Detail: "d", ReportedAt: 301},
	} {
		if err := b.EnqueueDelivery(ctx, srv.URL, occ); err != nil {
			t.Fatal(err)
		}
	}
	mu.Lock()
	statusByID["occ-500-a"] = http.StatusInternalServerError
	mu.Unlock()

	n, ferr = syncer.FlushPending(ctx)
	if n != 0 || ferr == nil || IsPermanentRejection(ferr) {
		t.Fatalf("500 FlushPending = (%d, %v), want (0, transient err)", n, ferr)
	}
	rem, err = b.PendingDeliveries(ctx, srv.URL)
	if err != nil || len(rem) != 2 {
		t.Fatalf("remaining after 500 = %d (err=%v), want 2", len(rem), err)
	}

	// 5. Same-destination guard: a syncer pointing at another URL must not send
	//    or drop items queued for srv.URL.
	var otherHits int
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(syncwire.SubmitIssueResponse{Accepted: true})
	}))
	t.Cleanup(otherSrv.Close)

	otherSyncer, _ := NewIssueSyncer(Config{URL: otherSrv.URL, Key: "k"})
	n, ferr = otherSyncer.FlushPending(ctx)
	if n != 0 || ferr != nil || otherHits != 0 {
		t.Fatalf("other destination flush = (%d, %v, hits=%d), want (0, nil, 0)", n, ferr, otherHits)
	}

	// Switching back to original destination delivers the queued items once server recovers.
	mu.Lock()
	statusByID["occ-500-a"] = http.StatusOK
	mu.Unlock()
	n, ferr = syncer.FlushPending(ctx)
	if n != 2 || ferr != nil {
		t.Fatalf("recovery flush = (%d, %v), want (2, nil)", n, ferr)
	}

	// Confirm IsPermanentRejection returns false for non-HTTP / auth / rate-limit errors.
	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound, http.StatusMethodNotAllowed, http.StatusTooManyRequests, http.StatusInternalServerError} {
		if IsPermanentRejection(&httpStatusError{method: "POST", path: "/v1/issues", status: "err", code: code}) {
			t.Errorf("code %d should not be permanent rejection", code)
		}
	}
	if IsPermanentRejection(errors.New("plain error")) {
		t.Error("plain error should not be permanent rejection")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
