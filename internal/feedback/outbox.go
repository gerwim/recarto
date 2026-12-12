package feedback

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// NormalizeDestination canonicalizes a sync server base URL for destination
// equality: trims whitespace, lowercases scheme and host when parseable, and
// strips trailing slashes.
func NormalizeDestination(rawURL string) string {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return ""
	}
	if u, err := url.Parse(s); err == nil && u.Scheme != "" && u.Host != "" {
		u.Scheme = strings.ToLower(u.Scheme)
		u.Host = strings.ToLower(u.Host)
		u.Path = strings.TrimRight(u.Path, "/")
		return u.String()
	}
	return strings.TrimRight(s, "/")
}

// EnqueueDelivery durably queues one issue occurrence for delivery to
// destination (normalized).
func (b *Bundle) EnqueueDelivery(ctx context.Context, destination string, occ syncwire.IssueOccurrence) error {
	if occ.OccurrenceID == "" {
		return fmt.Errorf("feedback: occurrence_id is required")
	}
	dest := NormalizeDestination(destination)
	if dest == "" {
		return fmt.Errorf("feedback: destination is required")
	}
	payload, err := json.Marshal(occ)
	if err != nil {
		return err
	}
	createdAt := occ.ReportedAt
	if createdAt == 0 {
		clk := b.clk
		if clk == nil {
			clk = clock.Real{}
		}
		createdAt = clk.Now().UnixMilli()
	}
	return b.Store.WriteTx(ctx, func(c store.Conn) error {
		_, err := c.ExecContext(ctx,
			`INSERT OR REPLACE INTO issue_delivery_outbox(occurrence_id, destination, payload, created_at)
			 VALUES (?,?,?,?)`,
			occ.OccurrenceID, dest, string(payload), createdAt)
		return err
	})
}

// PendingDeliveries returns queued occurrences for destination (normalized),
// oldest first (created_at, occurrence_id). Occurrences queued for other
// destinations are excluded.
func (b *Bundle) PendingDeliveries(ctx context.Context, destination string) ([]syncwire.IssueOccurrence, error) {
	dest := NormalizeDestination(destination)
	if dest == "" {
		return nil, nil
	}
	rows, err := b.Store.DB.QueryContext(ctx,
		`SELECT payload FROM issue_delivery_outbox
		  WHERE destination = ?
		  ORDER BY created_at ASC, occurrence_id ASC`, dest)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }() // read query; close only releases the cursor
	var out []syncwire.IssueOccurrence
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var occ syncwire.IssueOccurrence
		if err := json.Unmarshal([]byte(raw), &occ); err != nil {
			return nil, err
		}
		out = append(out, occ)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// DeletePending removes occurrenceID from the pending delivery outbox (after
// confirmed delivery or after a permanent per-payload rejection by the server).
func (b *Bundle) DeletePending(ctx context.Context, occurrenceID string) error {
	if occurrenceID == "" {
		return nil
	}
	return b.Store.WriteTx(ctx, func(c store.Conn) error {
		_, err := c.ExecContext(ctx,
			`DELETE FROM issue_delivery_outbox WHERE occurrence_id = ?`, occurrenceID)
		return err
	})
}
