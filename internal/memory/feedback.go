package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/store"
)

// FeedbackOccurrenceResult is the outcome of ingesting one remote issue
// occurrence into the central inbox store.
type FeedbackOccurrenceResult struct {
	IssueID      string
	Reinforced   bool
	Deduplicated bool // true when occurrenceID was already recorded previously
}

// FeedbackOptionalKeys are the optional string fields a feedback memory's
// Extra may carry. The sync server stores exactly these and a reinforcing
// occurrence backfills them, so both sides must read this one list.
var FeedbackOptionalKeys = []string{
	"severity",
	"tool",
	"repro",
	"suggested_fix",
	"recarto_version",
	"source_repo_id",
	"source_repo_name",
}

// RecordFeedbackOccurrence atomically ingests one remote report_recarto_issue
// occurrence into this store.
func (e *Engine) RecordFeedbackOccurrence(ctx context.Context, occurrenceID string, nm NewMemory) (FeedbackOccurrenceResult, error) {
	if occurrenceID == "" {
		return FeedbackOccurrenceResult{}, fmt.Errorf("memory: occurrence_id is required")
	}
	if nm.Kind != KindFeedback {
		return FeedbackOccurrenceResult{}, fmt.Errorf("memory: expected kind %q, got %q", KindFeedback, nm.Kind)
	}
	if err := checkNewMemory(nm); err != nil {
		return FeedbackOccurrenceResult{}, err
	}

	set := shingleSet(nm.Body)
	bands := bandHashes(minHashSignature(set))
	sim := simHash64(set)
	now := e.clk.Now().UnixMilli()

	var res FeedbackOccurrenceResult
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		var existingID string
		err := c.QueryRowContext(ctx,
			`SELECT issue_id FROM issue_occurrences WHERE occurrence_id = ?`, occurrenceID).Scan(&existingID)
		if err == nil {
			res = FeedbackOccurrenceResult{IssueID: existingID, Deduplicated: true}
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		candID, matched, _, err := e.findNearDup(ctx, c, KindFeedback, bands, set, nil, true)
		if err != nil {
			return err
		}
		if matched {
			if err := e.reinforceFeedbackOccurrenceTx(ctx, c, candID, nm, now); err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx,
				`INSERT INTO issue_occurrences(occurrence_id, issue_id, received_at) VALUES (?,?,?)`,
				occurrenceID, candID, now); err != nil {
				return err
			}
			res = FeedbackOccurrenceResult{IssueID: candID, Reinforced: true}
			return nil
		}

		newID := ids.New()
		searchText := BuildSearchText(nm.Title, nm.Body, nm.Refs)
		if err := e.insert(ctx, c, newID, nm, searchText, sim, bands, now, nil); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx,
			`INSERT INTO issue_occurrences(occurrence_id, issue_id, received_at) VALUES (?,?,?)`,
			occurrenceID, newID, now); err != nil {
			return err
		}
		res = FeedbackOccurrenceResult{IssueID: newID}
		return nil
	})
	return res, err
}

func (e *Engine) reinforceFeedbackOccurrenceTx(ctx context.Context, c store.Conn, id string, nm NewMemory, now int64) error {
	var title, body, extraRaw string
	var curUpdatedAt int64
	if err := c.QueryRowContext(ctx,
		`SELECT title, body, extra, updated_at FROM memories WHERE id = ?`, id).Scan(
		&title, &body, &extraRaw, &curUpdatedAt); err != nil {
		return err
	}
	beforeRefs, err := e.loadRefsTx(ctx, c, id)
	if err != nil {
		return err
	}
	updatedAt := max(curUpdatedAt, now)
	if err := e.reinforce(ctx, c, id, nm, updatedAt); err != nil {
		return err
	}
	if mergedJSON, changed, err := backfillFeedbackExtra(extraRaw, nm.Extra); err != nil {
		return err
	} else if changed {
		if _, err := c.ExecContext(ctx, `UPDATE memories SET extra = ? WHERE id = ?`, mergedJSON, id); err != nil {
			return err
		}
	}
	afterRefs, err := e.loadRefsTx(ctx, c, id)
	if err != nil {
		return err
	}
	if len(afterRefs) != len(beforeRefs) {
		searchText := BuildSearchText(title, body, afterRefs)
		if _, err := c.ExecContext(ctx, `UPDATE memories SET search_text = ? WHERE id = ?`, searchText, id); err != nil {
			return err
		}
		if err := e.lex.Delete(ctx, c, id); err != nil {
			return err
		}
		if err := e.lex.Index(ctx, c, id, searchText); err != nil {
			return err
		}
	}
	return nil
}

func backfillFeedbackExtra(existingJSON string, incoming map[string]any) (string, bool, error) {
	if len(incoming) == 0 {
		return "", false, nil
	}
	existing := map[string]any{}
	if existingJSON != "" {
		if err := json.Unmarshal([]byte(existingJSON), &existing); err != nil {
			return "", false, err
		}
	}
	changed := false
	for _, k := range FeedbackOptionalKeys {
		inVal, _ := incoming[k].(string)
		if inVal == "" {
			continue
		}
		curVal, _ := existing[k].(string)
		if curVal != "" {
			continue
		}
		existing[k] = inVal
		changed = true
	}
	if !changed {
		return "", false, nil
	}
	out, err := marshalExtra(existing)
	return out, true, err
}

// FeedbackResolveStatus classifies the outcome of resolving a feedback report.
type FeedbackResolveStatus string

const (
	FeedbackResolved     FeedbackResolveStatus = "resolved"
	FeedbackAlreadyFixed FeedbackResolveStatus = "already_fixed"
	FeedbackNotFound     FeedbackResolveStatus = "not_found"
)

// FeedbackResolveResult is the atomic outcome of ResolveFeedbackWithResult.
type FeedbackResolveResult struct {
	Status FeedbackResolveStatus
	FixRef string // newly recorded note on FeedbackResolved; preserved existing note on FeedbackAlreadyFixed
}

// ResolveFeedbackWithResult atomically marks an active feedback report resolved
// (active→resolved), optionally recording a resolution note in Extra. If the
// report is already resolved, it preserves the existing resolution_note and
// updated_at and reports FeedbackAlreadyFixed.
func (e *Engine) ResolveFeedbackWithResult(ctx context.Context, id, note string) (FeedbackResolveResult, error) {
	var out FeedbackResolveResult
	now := e.clk.Now().UnixMilli()
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		var res sql.Result
		var err error
		if note != "" {
			res, err = c.ExecContext(ctx,
				`UPDATE memories
				    SET status='resolved', updated_at=?,
				        extra=json_set(extra, '$.resolution_note', ?)
				  WHERE id=? AND kind='feedback' AND status='active'`,
				now, note, id)
		} else {
			res, err = c.ExecContext(ctx,
				`UPDATE memories SET status='resolved', updated_at=?
				  WHERE id=? AND kind='feedback' AND status='active'`,
				now, id)
		}
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n > 0 {
			if err := e.lex.Delete(ctx, c, id); err != nil {
				return err
			}
			if err := e.markDirty(ctx, c, id, now); err != nil {
				return err
			}
			out = FeedbackResolveResult{Status: FeedbackResolved, FixRef: note}
			return nil
		}

		var status, extraRaw string
		err = c.QueryRowContext(ctx,
			`SELECT status, extra FROM memories WHERE id=? AND kind='feedback'`, id).Scan(&status, &extraRaw)
		if errors.Is(err, sql.ErrNoRows) {
			out = FeedbackResolveResult{Status: FeedbackNotFound}
			return nil
		}
		if err != nil {
			return err
		}
		if status != "resolved" {
			out = FeedbackResolveResult{Status: FeedbackNotFound}
			return nil
		}
		var existingNote string
		if extraRaw != "" {
			var extra map[string]any
			if err := json.Unmarshal([]byte(extraRaw), &extra); err != nil {
				return err
			}
			existingNote, _ = extra["resolution_note"].(string)
		}
		out = FeedbackResolveResult{Status: FeedbackAlreadyFixed, FixRef: existingNote}
		return nil
	})
	return out, err
}

// ResolveFeedback marks an active feedback report resolved (active→resolved),
// optionally recording a resolution note in Extra. It mirrors CompleteTodo for the
// feedback kind: safe to call repeatedly, returning (false, nil) when no active
// feedback with that id exists. The row is dropped from the lexical index so a
// resolved report stops surfacing as a recall candidate.
func (e *Engine) ResolveFeedback(ctx context.Context, id, note string) (bool, error) {
	res, err := e.ResolveFeedbackWithResult(ctx, id, note)
	if err != nil {
		return false, err
	}
	return res.Status == FeedbackResolved, nil
}
