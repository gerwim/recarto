package memory

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gerwim/recarto/internal/store"
)

// ImportMemory is a portable memory record from a team snapshot.
type ImportMemory struct {
	ID                 string
	Kind               Kind
	Title              string
	Body               string
	Refs               []Ref
	Branch             string
	Author             string
	Source             string
	Confidence         float64
	ReinforcementCount int
	Pinned             bool
	CreatedAt          int64
	Extra              map[string]any
}

// ImportOutcome is the result of merging one snapshot record.
type ImportOutcome int

const (
	ImportSkipped    ImportOutcome = iota // id already present locally (idempotent re-import)
	ImportInserted                        // new memory, snapshot metadata preserved
	ImportReinforced                      // near-duplicate of an existing memory → reinforced
)

// ImportMemory merges one snapshot record into the store, reusing the same
// MinHash near-dup path as Record. Identity is the snapshot id (idempotent
// re-import); a different id whose body is a near-duplicate reinforces the
// existing memory so independently-authored copies converge.
func (e *Engine) ImportMemory(ctx context.Context, im ImportMemory) (ImportOutcome, string, error) {
	if !im.Kind.Valid() {
		return ImportSkipped, "", errInvalidKind
	}
	nm := NewMemory{
		Kind: im.Kind, Title: im.Title, Body: im.Body, Refs: im.Refs,
		Branch: im.Branch, Author: im.Author, Source: im.Source,
		Pinned: im.Pinned, Extra: im.Extra,
	}
	searchText := BuildSearchText(nm.Title, nm.Body, nm.Refs)
	set := shingleSet(nm.Body)
	bands := bandHashes(minHashSignature(set))
	sim := simHash64(set)
	now := e.clk.Now().UnixMilli()

	outcome := ImportSkipped
	retID := im.ID
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		var exists int
		if err := c.QueryRowContext(ctx,
			`SELECT 1 FROM memories WHERE id=? LIMIT 1`, im.ID).Scan(&exists); err == nil {
			outcome = ImportSkipped
			return nil
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// A stale committed .recarto/memory.jsonl snapshot may still list an id
		// that HTTP sync has since forgotten elsewhere (the row and its MinHash
		// bands were already deleted, so findNearDup below has nothing left to
		// match against). Without this guard, that id would look identical to a
		// fresh insert and resurrect a memory the fleet already agreed to forget.
		if covered, terr := e.tombstoneCovers(ctx, c, im.ID, im.CreatedAt); terr != nil {
			return terr
		} else if covered {
			outcome = ImportSkipped
			return nil
		}

		candID, found, _, ferr := e.findNearDup(ctx, c, im.Kind, bands, set, nil, true)
		if ferr != nil {
			return ferr
		}
		if found {
			outcome, retID = ImportReinforced, candID
			if rerr := e.reinforce(ctx, c, candID, nm, now); rerr != nil {
				return rerr
			}
			// Spec §6: an incoming snapshot record keeps the HIGHER pinned/confidence
			// of the two near-duplicates (reinforce alone only ratchets confidence +0.1
			// and never pins).
			if _, uerr := c.ExecContext(ctx,
				`UPDATE memories SET pinned = MAX(pinned, ?), confidence = MAX(confidence, ?) WHERE id=?`,
				boolToInt(im.Pinned), clampConfidence(im.Confidence), candID); uerr != nil {
				return uerr
			}
			// im.ID never becomes its own row (candID absorbs it), but a later HTTP
			// sync tombstone for im.ID — authored on the machine that originated
			// this snapshot record under its own id — must still resolve to and
			// delete candID, exactly like SyncApply's identical alias recording
			// (syncApplyAbsent) already does for an HTTP-sourced near-dup merge.
			// Without this, SyncApply's tombstone branch finds no memory_sync_merges
			// row for im.ID, tombstones a non-existent id, and leaves candID live
			// and recallable forever.
			if merr := e.upsertSyncMerge(ctx, c, im.ID, candID, im.CreatedAt); merr != nil {
				return merr
			}
			// This machine now holds content a remote sync peer may not have yet
			// (the snapshot could have arrived via the committed .recarto/memory.jsonl
			// file, not via HTTP sync) — queue it for the next push.
			return e.markDirty(ctx, c, candID, now)
		}

		// insert stamps both created_at and updated_at from im.CreatedAt, so an
		// imported memory preserves its original timestamps rather than appearing
		// artificially fresh in recency-ranked recall.
		if err := e.insert(ctx, c, im.ID, nm, searchText, sim, bands, im.CreatedAt, nil); err != nil {
			return err
		}
		// im.ID may carry a stale memory_sync_merges alias from an earlier merge
		// (see syncApplyAbsent's identical precaution): retire it now that im.ID
		// is a real row again, so a later tombstone for im.ID resolves to im.ID
		// itself rather than being misdirected through a defunct alias.
		if err := e.clearSyncMerge(ctx, c, im.ID); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx,
			`UPDATE memories SET confidence=?, reinforcement_count=? WHERE id=?`,
			clampConfidence(im.Confidence), im.ReinforcementCount, im.ID); err != nil {
			return err
		}
		outcome = ImportInserted
		return e.markDirty(ctx, c, im.ID, now)
	})
	if err != nil {
		return ImportSkipped, "", err
	}
	if outcome != ImportSkipped {
		_ = e.led.Incr(ctx, "lifetime", "memories_recorded", 1)
	}
	return outcome, retID, nil
}

func clampConfidence(c float64) float64 {
	if c <= 0 {
		return 1.0 // missing/zero (or corrupt negative) → default full confidence
	}
	if c > 1.0 {
		return 1.0
	}
	return c
}
