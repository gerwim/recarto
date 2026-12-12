package remotesync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/gerwim/recarto/internal/feedback"
	"github.com/gerwim/recarto/internal/syncwire"
)

// IsPermanentRejection reports whether err is a definitive per-payload server
// rejection (400 Bad Request, 413 Request Entity Too Large, or 422
// Unprocessable Entity) that will never succeed on retry. Transport/timeout
// errors, 401/403 auth errors, 404/405 unupgraded-server errors, 429 rate
// limits, 5xx errors, and unconfirmed 200 responses return false so they remain
// queued for retry.
func IsPermanentRejection(err error) bool {
	var se *httpStatusError
	if !errors.As(err, &se) {
		return false
	}
	switch se.code {
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge, http.StatusUnprocessableEntity:
		return true
	default:
		return false
	}
}

// IssueSyncer delivers report_recarto_issue occurrences one-way to the
// configured sync server and retries pending deliveries for the same
// destination. It needs no Git repository identity.
type IssueSyncer struct {
	destination string
	client      *Client
	interval    time.Duration
	timeout     time.Duration
	deadline    func(context.Context) (context.Context, context.CancelFunc)
}

// NewIssueSyncer returns an IssueSyncer for cfg, or ok=false when sync URL/key
// are not configured.
func NewIssueSyncer(cfg Config) (*IssueSyncer, bool) {
	if !cfg.Enabled() {
		return nil, false
	}
	dest := feedback.NormalizeDestination(cfg.URL)
	if dest == "" {
		return nil, false
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	s := &IssueSyncer{
		destination: dest,
		client:      &Client{BaseURL: cfg.URL, Key: cfg.Key, HTTP: &http.Client{Timeout: timeout}},
		interval:    interval,
		timeout:     timeout,
	}
	s.deadline = func(ctx context.Context) (context.Context, context.CancelFunc) {
		return context.WithTimeout(ctx, s.timeout)
	}
	return s, true
}

// Destination returns the normalized sync server base URL this syncer delivers to.
func (s *IssueSyncer) Destination() string {
	if s == nil {
		return ""
	}
	return s.destination
}

// Interval returns the configured periodic sync interval.
func (s *IssueSyncer) Interval() time.Duration {
	if s == nil || s.interval <= 0 {
		return DefaultInterval
	}
	return s.interval
}

// Deliver persists occ in b's pending outbox for s.Destination() and attempts
// immediate bounded delivery. On server confirmation (200 + accepted=true),
// it removes occ from the outbox and opportunistically flushes earlier pending
// occurrences for the same destination within the remaining wait budget.
// On a permanent rejection (400/413/422), it removes occ from the outbox so it
// cannot block later retries and returns (false, err). On transient/server-wide
// errors or timeouts, occ remains queued and Deliver returns (false, err).
// Returns (true, nil) only when the server confirmed saving occ.
func (s *IssueSyncer) Deliver(ctx context.Context, b *feedback.Bundle, occ syncwire.IssueOccurrence) (delivered bool, err error) {
	enqueued := false
	var enqueueErr error
	if b != nil {
		if enqueueErr = b.EnqueueDelivery(ctx, s.destination, occ); enqueueErr == nil {
			enqueued = true
		}
	}

	dctx, cancel := s.deadline(ctx)
	defer cancel()

	submitErr := s.client.SubmitIssue(dctx, occ)
	if submitErr != nil {
		if enqueued && IsPermanentRejection(submitErr) {
			if derr := b.DeletePending(ctx, occ.OccurrenceID); derr != nil {
				return false, errors.Join(submitErr, derr)
			}
		}
		if enqueueErr != nil {
			return false, errors.Join(submitErr, enqueueErr)
		}
		return false, submitErr
	}

	if enqueued {
		// Server already durably saved occ; if local outbox deletion fails, a
		// future retry of the same occurrence_id is an idempotent no-op.
		_ = b.DeletePending(ctx, occ.OccurrenceID)
	}

	if b != nil {
		// Opportunistically flush older pending occurrences within the remaining
		// wait budget. Failures on older items must not downgrade the just-confirmed
		// delivery of occ; permanent rejections are still surfaced to stderr.
		if _, ferr := s.flushBundle(dctx, b); ferr != nil && IsPermanentRejection(ferr) {
			fmt.Fprintf(os.Stderr, "recarto: dropped rejected issue report: %v\n", ferr)
		}
	}
	return true, nil
}

// FlushPending opens the local feedback store if it already exists and retries
// pending deliveries matching s.Destination() oldest-first.
func (s *IssueSyncer) FlushPending(ctx context.Context) (delivered int, err error) {
	b, err := feedback.OpenExisting(nil)
	if err != nil || b == nil {
		return 0, err
	}
	defer func() { _ = b.Close() }() // read/delete writes commit before Close
	return s.flushBundle(ctx, b)
}

func (s *IssueSyncer) flushBundle(ctx context.Context, b *feedback.Bundle) (int, error) {
	pending, err := b.PendingDeliveries(ctx, s.destination)
	if err != nil || len(pending) == 0 {
		return 0, err
	}
	delivered := 0
	var errs []error
	for _, occ := range pending {
		dctx, cancel := s.deadline(ctx)
		serr := s.client.SubmitIssue(dctx, occ)
		cancel()
		if serr == nil {
			if derr := b.DeletePending(ctx, occ.OccurrenceID); derr != nil {
				errs = append(errs, derr)
			}
			delivered++
			continue
		}
		if IsPermanentRejection(serr) {
			errs = append(errs, serr)
			if derr := b.DeletePending(ctx, occ.OccurrenceID); derr != nil {
				errs = append(errs, derr)
			}
			continue
		}
		errs = append(errs, serr)
		break
	}
	return delivered, errors.Join(errs...)
}
