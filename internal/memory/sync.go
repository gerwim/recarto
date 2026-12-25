package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// SyncOutcome is the result of merging one wire record via SyncApply.
type SyncOutcome int

const (
	// SyncNoop means the record produced no observable change: an idempotent
	// re-application, or a resurrection attempt dropped by the tombstone guard.
	// Callers (the sync server in particular) must NOT advance any cursor/seq
	// for a Noop, or a repeated no-op push/pull would grow forever.
	SyncNoop SyncOutcome = iota
	SyncInserted
	SyncUpdated
	SyncReinforced
	SyncTombstoned
)

// SyncApply merges one wire record (from a pull or a push) into the store and
// returns the outcome plus the id of the CANONICAL affected row. The canonical
// id differs from rec.ID exactly when rec has no local id match but reinforces
// an existing near-duplicate (SyncReinforced) — callers must index/report the
// existing id, not rec.ID, since rec.ID may never exist as a row.
//
// Semantics, in priority order (mirrors ImportMemory's insert-or-reinforce
// convergence, extended with update-by-id and tombstones for sync):
//
//  1. rec.Deleted (tombstone): resolve rec.ID through memory_sync_merges to
//     its canonical id first (rec.ID may be a non-canonical id this store
//     previously merged into another row via a near-duplicate reinforce,
//     which never creates a row at rec.ID — deleting rec.ID verbatim would
//     then silently no-op while the real row survives), delete that row if
//     it exists and is not newer than the tombstone, then record/extend the
//     tombstone at the resolved (canonical) id.
//  2. A tombstone already covers rec.ID (or, when rec.ID was previously
//     merged into a different canonical row via step 4, a tombstone covers
//     that canonical id) at >= rec.UpdatedAt: drop rec — an older non-deleted
//     record must never resurrect a later delete, including one recorded
//     under an alias's canonical id.
//  3. rec.ID exists locally: LWW-overwrite content when rec is newer, else
//     keep local content; either way MAX the soft signals (confidence,
//     reinforcement_count, pinned) and union refs, never regressing them.
//  4. rec.ID absent but a near-duplicate exists: reinforce it (converges
//     independently-authored copies), MAX-ing pinned/confidence.
//  5. Otherwise: insert rec verbatim, preserving its original timestamps.
//
// SyncApply never touches memory_sync_outbox: it is the READ side of sync
// (applying something already known elsewhere), so it must never mark the
// merged row dirty for push — that would echo a just-pulled record straight
// back out. Only local authoring paths (Record, ImportMemory, dedup merge)
// call markDirty.
func (e *Engine) SyncApply(ctx context.Context, rec syncwire.Record) (SyncOutcome, string, error) {
	var outcome SyncOutcome
	var canonID string
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		var err error
		outcome, canonID, err = e.SyncApplyTx(ctx, c, rec)
		return err
	})
	if err != nil {
		return SyncNoop, "", err
	}
	return outcome, canonID, nil
}

// ValidateSyncRecord checks the portable constraints before applying a
// multi-store archive. A tombstone carries only an identity and clock.
func ValidateSyncRecord(rec syncwire.Record) error {
	if strings.TrimSpace(rec.ID) == "" {
		return errors.New("memory: sync record requires an id")
	}
	if rec.Deleted {
		return nil
	}
	if !Kind(rec.Kind).Valid() {
		return errInvalidKind
	}
	switch rec.Status {
	case "", "active", "superseded", "archived", "done", "resolved":
	default:
		return fmt.Errorf("memory: invalid status %q", rec.Status)
	}
	for _, ref := range rec.Refs {
		switch RefType(ref.Type) {
		case RefFile, RefSymbol, RefTag:
		default:
			return fmt.Errorf("memory: invalid reference type %q", ref.Type)
		}
	}
	for _, v := range rec.Votes {
		if strings.TrimSpace(v.SessionID) == "" || !Verdict(v.Verdict).Valid() {
			return errors.New("memory: invalid session vote")
		}
	}
	return nil
}

// SyncApplyTx merges a record in the caller's write transaction. This lets
// the client commit a page with its cursor, and the server commit it with
// the corresponding change index. A non-nil error must abort the transaction.
func (e *Engine) SyncApplyTx(ctx context.Context, c store.Conn, rec syncwire.Record) (SyncOutcome, string, error) {
	if err := ValidateSyncRecord(rec); err != nil {
		return SyncNoop, "", err
	}
	now := e.clk.Now().UnixMilli()
	if rec.Deleted {
		// Near-duplicate merges store only the canonical row. Resolve the
		// originating ID before deleting the row and recording its tombstone.
		target, _, merged, err := e.getSyncMerge(ctx, c, rec.ID)
		if err != nil {
			return SyncNoop, "", err
		}
		if !merged {
			target = rec.ID
		}
		tombAt, hasTomb, err := e.getTombstone(ctx, c, target)
		if err != nil {
			return SyncNoop, "", err
		}
		out, err := e.applyTombstoneRow(ctx, c, target, rec.UpdatedAt, tombAt, hasTomb)
		return out, target, err
	}
	if covered, err := e.tombstoneCovers(ctx, c, rec.ID, rec.UpdatedAt); err != nil || covered {
		return SyncNoop, rec.ID, err
	}
	if rec.Status == "superseded" && rec.SupersededBy != "" {
		target, _, merged, err := e.getSyncMerge(ctx, c, rec.SupersededBy)
		if err != nil {
			return SyncNoop, "", err
		}
		if merged {
			rec.SupersededBy = target
		}
	}
	local, exists, err := loadLocalRowTx(ctx, c, rec.ID)
	if err != nil {
		return SyncNoop, "", err
	}
	if exists && local.status == "superseded" {
		// Compaction keeps an inactive row for one cycle. If a peer writes
		// to its mapped ID sooner, collect that row here so alias resolution
		// handles replays and divergent edits exactly as it would after GC.
		result, err := c.ExecContext(ctx, `DELETE FROM memories WHERE id=? AND status='superseded'
    AND EXISTS(SELECT 1 FROM memory_sync_merges a WHERE a.id=memories.id
               AND a.canonical_id=memories.superseded_by)`, rec.ID)
		if err != nil {
			return SyncNoop, "", err
		}
		removed, err := result.RowsAffected()
		if err != nil {
			return SyncNoop, "", err
		}
		exists = removed == 0
	}
	if !exists {
		return e.syncApplyAbsent(ctx, c, rec, now)
	}
	out, err := e.syncApplyExisting(ctx, c, rec, local, false, now)
	return out, local.id, err
}

// A later edit to an alias can make it a distinct note. Send it through
// normal deduplication again so a subsequent tombstone cannot erase the
// unrelated original.
func (local localRow) represents(nm NewMemory) bool {
	existing := claim{title: local.title, body: local.body, branch: local.branch, cause: memtext.Cause(local.bugExtra)}
	return local.kind == nm.Kind && existing.compatible(nm.Kind, nm.claim()) &&
		(local.body == nm.Body || jaccard(shingleSet(local.body), shingleSet(nm.Body)) >= dedupThreshold)
}

func (e *Engine) syncApplyAliasTx(ctx context.Context, c store.Conn, rec syncwire.Record, nm NewMemory, incomingStatus string, now int64) (handled bool, outcome SyncOutcome, canonOut string, err error) {
	canonID, mergedAt, ok, err := e.getSyncMerge(ctx, c, rec.ID)
	if err != nil || !ok {
		return false, SyncNoop, "", err
	}
	local, exists, cerr := loadLocalRowTx(ctx, c, canonID)
	if cerr != nil {
		return false, SyncNoop, "", cerr
	}
	if !exists {
		return false, SyncNoop, "", nil
	}
	switch {
	case incomingStatus == "active" && rec.UpdatedAt > mergedAt:
		if rec.SupersedesID != "" || !local.represents(nm) {
			return false, SyncNoop, "", nil
		}
		if _, err := e.syncApplyExisting(ctx, c, rec, local, true, now); err != nil {
			return false, SyncNoop, "", err
		}
		if err := e.upsertSyncMerge(ctx, c, rec.ID, canonID, rec.UpdatedAt); err != nil {
			return false, SyncNoop, "", err
		}
		return true, SyncReinforced, canonID, nil
	case (incomingStatus == "active" && rec.UpdatedAt <= mergedAt) || (incomingStatus == "archived" && rec.DisputeArchived):
		out, err := e.syncApplyExisting(ctx, c, rec, local, false, now)
		changed := out != SyncNoop
		if err != nil {
			return false, SyncNoop, "", err
		}
		if changed && rec.UpdatedAt > mergedAt {
			if err := e.upsertSyncMerge(ctx, c, rec.ID, canonID, rec.UpdatedAt); err != nil {
				return false, SyncNoop, "", err
			}
		}
		if changed {
			return true, SyncUpdated, canonID, nil
		}
		return true, SyncNoop, canonID, nil
	default:
		mapped := rec
		mapped.ID = canonID
		outcome, err = e.syncApplyExisting(ctx, c, mapped, local, false, now)
		if err != nil {
			return false, SyncNoop, "", err
		}
		if rec.UpdatedAt > mergedAt {
			if err := e.upsertSyncMerge(ctx, c, rec.ID, canonID, rec.UpdatedAt); err != nil {
				return false, SyncNoop, "", err
			}
		}
		return true, outcome, canonID, nil
	}
}

func (e *Engine) syncInsertAbsentTx(ctx context.Context, c store.Conn, rec syncwire.Record, nm NewMemory, set map[string]struct{}, bands [lshBands]uint64, incomingStatus string, votesToPersist map[string]SessionVote) (SyncOutcome, string, error) {
	searchText := nm.searchText()
	sim := simHash64(set)
	// Do not mutate any local superseded target inside insert() during absent-insert;
	// the target's own superseded update syncs independently.
	insertNM := nm
	insertNM.SupersedesID = ""
	if err := e.insert(ctx, c, rec.ID, insertNM, searchText, sim, bands, rec.CreatedAt, nil); err != nil {
		return SyncNoop, "", err
	}
	if err := e.clearSyncMerge(ctx, c, rec.ID); err != nil {
		return SyncNoop, "", err
	}
	if len(votesToPersist) > 0 {
		if err := writeVotesTx(ctx, c, rec.ID, votesToPersist); err != nil {
			return SyncNoop, "", err
		}
	}
	derived := deriveFeedback(votesToPersist)
	finalStatus, finalDA := reconcileDisputeStatus(
		incomingStatus, rec.Pinned, rec.DisputeArchived && incomingStatus == "archived",
		derived.ActiveDisputeCount, DisputeArchiveThreshold(),
	)
	var archivedEpoch int64
	if finalStatus == "archived" {
		epoch, err := getMetaInt(ctx, c, metaActivityEpoch, 1)
		if err != nil {
			return SyncNoop, "", err
		}
		archivedEpoch = epoch
	}
	if _, err := c.ExecContext(ctx,
		`UPDATE memories
		    SET updated_at=?, confidence=?, reinforcement_count=?,
		        status=?, superseded_by=?, supersedes_id=?,
		        dispute_archived=?, archived_epoch=?,
		        upvote_count=?, noise_count=?, downvote_count=?, last_verified_at=?,
		        disputed_at=?, dispute_reason=?, active_dispute_count=?
		  WHERE id=?`,
		rec.UpdatedAt, clampConfidence(rec.Confidence), rec.ReinforcementCount,
		finalStatus, nullStr(rec.SupersededBy), rec.SupersedesID,
		boolToInt(finalDA), archivedEpoch,
		derived.UpvoteCount, derived.NoiseCount, derived.DownvoteCount, derived.LastVerifiedAt,
		derived.DisputedAt, derived.DisputeReason, derived.ActiveDisputeCount,
		rec.ID); err != nil {
		return SyncNoop, "", err
	}
	if finalStatus != "active" {
		if err := e.lex.Delete(ctx, c, rec.ID); err != nil {
			return SyncNoop, "", err
		}
	}
	return SyncInserted, rec.ID, nil
}

// syncApplyAbsent handles a rec whose id has no local row.
func (e *Engine) syncApplyAbsent(ctx context.Context, c store.Conn, rec syncwire.Record, now int64) (SyncOutcome, string, error) {
	incomingStatus := rec.Status
	if incomingStatus == "" {
		incomingStatus = "active"
	}
	incomingVotes, _ := mergeVotes(nil, votesFromWire(rec.Votes))
	incomingDerived := deriveFeedback(incomingVotes)
	effectiveStatus, _ := reconcileDisputeStatus(
		incomingStatus, rec.Pinned, rec.DisputeArchived && incomingStatus == "archived",
		incomingDerived.ActiveDisputeCount, DisputeArchiveThreshold(),
	)

	nm := NewMemory{
		Kind: Kind(rec.Kind), Title: rec.Title, Body: rec.Body, Refs: refsFromWire(rec.Refs),
		Branch: rec.Branch, Author: rec.Author, Source: rec.Source, Pinned: rec.Pinned,
		SupersedesID: rec.SupersedesID, Extra: rec.Extra,
	}
	set := shingleSet(rec.Body)
	bands := bandHashes(minHashSignature(set))

	handled, outcome, canonID, err := e.syncApplyAliasTx(ctx, c, rec, nm, incomingStatus, now)
	if err != nil || handled {
		return outcome, canonID, err
	}

	if effectiveStatus == "active" && rec.SupersedesID == "" {
		candID, found, _, err := findNearDup(ctx, c, nm, bands, set, nil, true)
		if err != nil {
			return SyncNoop, "", err
		}
		if found {
			local, exists, err := loadLocalRowTx(ctx, c, candID)
			if err != nil {
				return SyncNoop, "", err
			}
			if !exists {
				return SyncNoop, "", sql.ErrNoRows
			}
			if _, err := e.syncApplyExisting(ctx, c, rec, local, true, now); err != nil {
				return SyncNoop, "", err
			}
			if err := e.upsertSyncMerge(ctx, c, rec.ID, candID, rec.UpdatedAt); err != nil {
				return SyncNoop, "", err
			}
			return SyncReinforced, candID, nil
		}
	}

	return e.syncInsertAbsentTx(ctx, c, rec, nm, set, bands, incomingStatus, incomingVotes)
}

// applyTombstoneRow deletes the local row for targetID (unless a newer local
// edit beats the incoming delete) and records/extends the tombstone at
// targetID. targetID is the CANONICAL id to delete — the caller has already
// resolved rec.ID through memory_sync_merges when rec.ID was itself a
// non-canonical id previously merged into another row (a near-duplicate
// reinforce never creates a row at the incoming id, so deleting "rec.ID"
// verbatim would silently no-op while the real row survives under a
// different id). updatedAt is the tombstone's logical clock (rec.UpdatedAt).
// pushed=true because a tombstone reaching SyncApply always originates
// elsewhere (a pull from the server, or the server applying a client's push)
// — it is already known on at least one other side, so this side must never
// re-push it as if it were freshly authored here. Only Forget's direct call
// to upsertTombstone (pushed=false) marks a tombstone as needing an outbound
// push.
func (e *Engine) applyTombstoneRow(ctx context.Context, c store.Conn, targetID string, updatedAt int64, tombAt int64, hasTomb bool) (SyncOutcome, error) {
	var localUpdatedAt int64
	err := c.QueryRowContext(ctx, `SELECT updated_at FROM memories WHERE id=?`, targetID).Scan(&localUpdatedAt)
	switch {
	case err == nil:
		if updatedAt < localUpdatedAt {
			// A later local edit beats a stale tombstone: keep the local row and
			// do not record a tombstone that would shadow it.
			return SyncNoop, nil
		}
		if err := e.deleteMemoryRows(ctx, c, []string{targetID}); err != nil {
			return SyncNoop, err
		}
	case errors.Is(err, sql.ErrNoRows):
		if hasTomb && tombAt >= updatedAt {
			return SyncNoop, nil // already recorded at least this recent; nothing changed
		}
	default:
		return SyncNoop, err
	}
	if err := e.upsertTombstone(ctx, c, targetID, updatedAt, true); err != nil {
		return SyncNoop, err
	}
	return SyncTombstoned, nil
}

// getTombstone returns the recorded delete time for id, if any.
func (e *Engine) getTombstone(ctx context.Context, c store.Conn, id string) (int64, bool, error) {
	var at int64
	err := c.QueryRowContext(ctx, `SELECT deleted_at FROM memory_tombstones WHERE id=?`, id).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	return at, true, nil
}

// upsertTombstone records id as deleted at deletedAt (extending forward only:
// a later delete always wins, an earlier one never overwrites a later record).
// pushed carries forward from the existing row when the incoming deletedAt
// does not advance it, so a remote-learned tombstone (pushed=true) is never
// downgraded back to "needs push" by a stale re-application.
func (e *Engine) upsertTombstone(ctx context.Context, c store.Conn, id string, deletedAt int64, pushed bool) error {
	_, err := c.ExecContext(ctx,
		`INSERT INTO memory_tombstones(id, deleted_at, pushed) VALUES (?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   pushed = CASE WHEN excluded.deleted_at >= memory_tombstones.deleted_at
		                 THEN excluded.pushed ELSE memory_tombstones.pushed END,
		   deleted_at = MAX(memory_tombstones.deleted_at, excluded.deleted_at)`,
		id, deletedAt, boolToInt(pushed))
	return err
}

// getSyncMerge returns the canonical id and updated_at that incoming id was
// last merged into via a near-duplicate reinforce, if any.
func (e *Engine) getSyncMerge(ctx context.Context, c store.Conn, id string) (canonID string, updatedAt int64, ok bool, err error) {
	err = c.QueryRowContext(ctx,
		`SELECT canonical_id, updated_at FROM memory_sync_merges WHERE id=?`, id).
		Scan(&canonID, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", 0, false, nil
	}
	if err != nil {
		return "", 0, false, err
	}
	return canonID, updatedAt, true, nil
}

// upsertSyncMerge records that incoming id was merged into canonID at
// updatedAt (extending forward only, mirroring upsertTombstone: a later merge
// always advances the recorded watermark, an earlier/equal replay never
// regresses it — and, in the ordinary case, id always merges into the same
// canonID on every call since findNearDup is deterministic over unchanged
// content).
func (e *Engine) upsertSyncMerge(ctx context.Context, c store.Conn, id, canonID string, updatedAt int64) error {
	_, err := c.ExecContext(ctx,
		`INSERT INTO memory_sync_merges(id, canonical_id, updated_at) VALUES (?,?,?)
		 ON CONFLICT(id) DO UPDATE SET
		   canonical_id = excluded.canonical_id,
		   updated_at = MAX(memory_sync_merges.updated_at, excluded.updated_at)`,
		id, canonID, updatedAt)
	return err
}

// A delete of either the original or canonical identity prevents a stale
// snapshot or sync record from resurrecting the forgotten note.
func (e *Engine) tombstoneCovers(ctx context.Context, c store.Conn, id string, clock int64) (bool, error) {
	var covered bool
	err := c.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM memory_tombstones
		WHERE id IN (?, (SELECT canonical_id FROM memory_sync_merges WHERE id=?))
			AND deleted_at>=?)`, id, id, clock).Scan(&covered)
	return covered, err
}

// clearSyncMerge retires any recorded "id merged into some canonical row"
// alias for id. Called when id is (re)inserted as an actual row of its own,
// so a stale alias from a defunct prior merge can never misdirect a later
// tombstone for id to the wrong (possibly already-deleted) canonical id.
func (e *Engine) clearSyncMerge(ctx context.Context, c store.Conn, id string) error {
	_, err := c.ExecContext(ctx, `DELETE FROM memory_sync_merges WHERE id=?`, id)
	return err
}

// rewriteMinhash replaces id's MinHash band rows with bands (id's content, and
// therefore its bands, changed under an LWW overwrite).
func (e *Engine) rewriteMinhash(ctx context.Context, c store.Conn, id string, bands [lshBands]uint64) error {
	if _, err := c.ExecContext(ctx, `DELETE FROM memory_minhash WHERE memory_id=?`, id); err != nil {
		return err
	}
	return insertBands(ctx, c, id, bands)
}

// loadRefsTx reads id's current ref set on c (the same open transaction that
// just unioned incoming refs into memory_refs via INSERT OR IGNORE), so a
// search_text rebuild sees local ∪ incoming refs rather than only one side.
func (e *Engine) loadRefsTx(ctx context.Context, c store.Conn, id string) ([]Ref, error) {
	rows, err := c.QueryContext(ctx, `SELECT ref_type, ref_value, anchor_hash FROM memory_refs WHERE memory_id = ? ORDER BY ref_type, ref_value`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var refs []Ref
	for rows.Next() {
		var t, v, ah string
		if err := rows.Scan(&t, &v, &ah); err != nil {
			return nil, err
		}
		refs = append(refs, Ref{Type: RefType(t), Value: v, AnchorHash: ah})
	}
	return refs, rows.Err()
}

// refsFromWire converts wire refs to the engine's Ref type.
func refsFromWire(refs []syncwire.Ref) []Ref {
	out := make([]Ref, 0, len(refs))
	for _, r := range refs {
		out = append(out, Ref{Type: RefType(r.Type), Value: r.Value, AnchorHash: r.AnchorHash})
	}
	return out
}
