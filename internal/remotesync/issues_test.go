package remotesync

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"net/http"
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

type fakeIssueServer struct {
	url        string
	transport  http.RoundTripper
	mu         sync.Mutex
	statusByID map[string]int
	blockCh    chan struct{}
	enteredCh  chan struct{}
}

func newFakeIssueServer(t *testing.T) *fakeIssueServer {
	t.Helper()
	f := &fakeIssueServer{statusByID: map[string]int{}}
	f.url = "http://issues.test"
	f.transport = unixHTTPClient(t, http.HandlerFunc(f.handle)).Transport
	return f
}

// syncer returns an IssueSyncer delivering to f.
func (f *fakeIssueServer) syncer(t *testing.T) *IssueSyncer {
	t.Helper()
	s, ok := NewIssueSyncer(Config{URL: f.url, Key: "k", Timeout: 5 * time.Second})
	if !ok {
		t.Fatal("expected IssueSyncer to be enabled")
	}
	s.client.HTTP.Transport = f.transport
	return s
}

func (f *fakeIssueServer) setStatus(id string, code int) {
	f.mu.Lock()
	f.statusByID[id] = code
	f.mu.Unlock()
}

func (f *fakeIssueServer) handle(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path != "/v1/issues" || r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	occ, err := decodeIssueReq(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	f.mu.Lock()
	code := f.statusByID[occ.OccurrenceID]
	bCh, eCh := f.blockCh, f.enteredCh
	f.mu.Unlock()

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
	if code != 0 && code != http.StatusOK {
		http.Error(w, "status error", code)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(syncwire.SubmitIssueResponse{Accepted: true})
}

func openTestFeedbackBundle(t *testing.T) *feedback.Bundle {
	t.Helper()
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	b, err := feedback.Open(clock.NewFake(time.UnixMilli(1_700_000_000_000)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b
}

func TestIssueSyncerDeliverDeadlineTimeoutAndRejection(t *testing.T) {
	ctx := context.Background()
	b := openTestFeedbackBundle(t)
	fs := newFakeIssueServer(t)

	syncer := fs.syncer(t)

	// Verify Deliver sets a request context deadline even for context.Background().
	var sawClientDeadline bool
	baseRT := fs.transport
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
	syncer.client.HTTP.Transport = baseRT

	// Channel-triggered deadline timeout leaves occurrence queued and unconfirmed.
	fs.mu.Lock()
	fs.blockCh = make(chan struct{})
	fs.enteredCh = make(chan struct{}, 1)
	fs.mu.Unlock()
	origDeadline := syncer.deadline
	syncer.deadline = func(parent context.Context) (context.Context, context.CancelFunc) {
		cctx, cancel := context.WithCancel(parent)
		go func() {
			<-fs.enteredCh
			cancel()
		}()
		return cctx, cancel
	}
	delivered, err := syncer.Deliver(ctx, b, syncwire.IssueOccurrence{
		OccurrenceID: "occ-timeout", SignalType: "error", Title: "t1", Detail: "d1", ReportedAt: 100,
	})
	syncer.deadline = origDeadline
	fs.mu.Lock()
	close(fs.blockCh)
	fs.blockCh = nil
	fs.mu.Unlock()
	if delivered || err == nil || IsPermanentRejection(err) {
		t.Fatalf("timeout Deliver = (%v, %v), want (false, transient err)", delivered, err)
	}

	// Permanent 422 rejection during Deliver drops the item from the outbox.
	fs.setStatus("occ-422-direct", http.StatusUnprocessableEntity)
	delivered, err = syncer.Deliver(ctx, b, syncwire.IssueOccurrence{
		OccurrenceID: "occ-422-direct", SignalType: "error", Title: "bad", Detail: "d", ReportedAt: 150,
	})
	if delivered || !IsPermanentRejection(err) {
		t.Fatalf("422 Deliver = (%v, %v), want (false, permanent rejection)", delivered, err)
	}

	rem, err := b.PendingDeliveries(ctx, fs.url)
	if err != nil || len(rem) != 1 || rem[0].OccurrenceID != "occ-timeout" {
		t.Fatalf("pending = %+v (err=%v), want only [occ-timeout]", rem, err)
	}
}

func TestIssueSyncerHeadOfLineRejectionAndDestinationGuard(t *testing.T) {
	ctx := context.Background()
	b := openTestFeedbackBundle(t)
	fs := newFakeIssueServer(t)

	syncer := fs.syncer(t)

	// Head-of-line 422 is dropped and surfaced while valid items behind it deliver.
	for _, occ := range []syncwire.IssueOccurrence{
		{OccurrenceID: "occ-head-422", SignalType: "error", Title: "bad-head", Detail: "d", ReportedAt: 50},
		{OccurrenceID: "occ-tail-ok", SignalType: "gap", Title: "good-tail", Detail: "d", ReportedAt: 200},
	} {
		if err := b.EnqueueDelivery(ctx, fs.url, occ); err != nil {
			t.Fatal(err)
		}
	}
	fs.setStatus("occ-head-422", http.StatusUnprocessableEntity)

	n, ferr := syncer.FlushPending(ctx)
	if n != 1 || !IsPermanentRejection(ferr) {
		t.Fatalf("FlushPending = (%d, %v), want (1, permanent rejection)", n, ferr)
	}
	if rem, err := b.PendingDeliveries(ctx, fs.url); err != nil || len(rem) != 0 {
		t.Fatalf("remaining after head-of-line flush = %+v (err=%v), want empty", rem, err)
	}

	// Transient 500 stops flush and retains queued items.
	for _, occ := range []syncwire.IssueOccurrence{
		{OccurrenceID: "occ-500-a", SignalType: "error", Title: "a", Detail: "d", ReportedAt: 300},
		{OccurrenceID: "occ-500-b", SignalType: "error", Title: "b", Detail: "d", ReportedAt: 301},
	} {
		if err := b.EnqueueDelivery(ctx, fs.url, occ); err != nil {
			t.Fatal(err)
		}
	}
	fs.setStatus("occ-500-a", http.StatusInternalServerError)

	if n, ferr := syncer.FlushPending(ctx); n != 0 || ferr == nil || IsPermanentRejection(ferr) {
		t.Fatalf("500 FlushPending = (%d, %v), want (0, transient err)", n, ferr)
	}

	// Same-destination guard: another URL must not send or drop items queued for fs.url.
	var otherHits int
	otherClient := unixHTTPClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		otherHits++
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(syncwire.SubmitIssueResponse{Accepted: true})
	}))
	otherSyncer, _ := NewIssueSyncer(Config{URL: "http://other.test", Key: "k"})
	otherSyncer.client.HTTP.Transport = otherClient.Transport
	if n, ferr := otherSyncer.FlushPending(ctx); n != 0 || ferr != nil || otherHits != 0 {
		t.Fatalf("other destination flush = (%d, %v, hits=%d), want (0, nil, 0)", n, ferr, otherHits)
	}

	// Switching back delivers queued items once server recovers.
	fs.setStatus("occ-500-a", http.StatusOK)
	if n, ferr := syncer.FlushPending(ctx); n != 2 || ferr != nil {
		t.Fatalf("recovery flush = (%d, %v), want (2, nil)", n, ferr)
	}
}

func TestIsPermanentRejectionClassification(t *testing.T) {
	for _, code := range []int{http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity} {
		if !IsPermanentRejection(&httpStatusError{method: "POST", path: "/v1/issues", status: "err", code: code}) {
			t.Errorf("code %d should be permanent rejection", code)
		}
	}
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
