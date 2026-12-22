package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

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
	return e.SyncApplyTx(ctx, rec, nil)
}

// SyncApplyTx is SyncApply, but when the merge produces a genuine change
// (outcome != SyncNoop) it runs afterApply — with the canonical outcome/id —
// in the SAME write transaction before committing. This lets a caller couple
// an atomic side effect to the merge: the sync server uses it to bump its
// per-repo seq/sync_index bookkeeping in the identical transaction as the
// memory change, so a crash or error between "apply the change" and "index it
// for future pulls" is impossible — both commit together, or neither does.
func (e *Engine) SyncApplyTx(ctx context.Context, rec syncwire.Record, afterApply func(c store.Conn, outcome SyncOutcome, canonID string) error) (SyncOutcome, string, error) {
	if !rec.Deleted && !Kind(rec.Kind).Valid() {
		return SyncNoop, "", errInvalidKind
	}
	now := e.clk.Now().UnixMilli()
	outcome := SyncNoop
	canonID := rec.ID

	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		if rec.Deleted {
			// rec.ID may be a non-canonical id this store previously merged into
			// another row via a near-duplicate reinforce (syncApplyAbsent):
			// that reinforce never creates a row at rec.ID, so a delete must
			// resolve through memory_sync_merges to the row that actually needs
			// deleting, or the tombstone silently no-ops against an id that was
			// never a row here while the real (canonical) memory survives.
			target := rec.ID
			if aliasCanon, _, ok, err := e.getSyncMerge(ctx, c, rec.ID); err != nil {
				return err
			} else if ok {
				target = aliasCanon
			}
			tombAt, hasTomb, err := e.getTombstone(ctx, c, target)
			if err != nil {
				return err
			}
			outcome, err = e.applyTombstoneRow(ctx, c, target, rec.UpdatedAt, tombAt, hasTomb)
			if err != nil {
				return err
			}
			canonID = target
			if outcome != SyncNoop && afterApply != nil {
				return afterApply(c, outcome, canonID)
			}
			return nil
		}

		tombAt, hasTomb, err := e.getTombstone(ctx, c, rec.ID)
		if err != nil {
			return err
		}
		// rec.ID may be an alias this store previously merged into a different
		// canonical row (syncApplyAbsent's near-dup reinforce path never creates
		// a row at the incoming id, so rec.ID itself is never tombstoned
		// directly when the canonical row is later Forgotten under its own
		// id — only the canonical id is). Without also checking the canonical
		// id's tombstone here, a non-deleted record for rec.ID that arrives
		// after the canonical row was deleted — but whose updated_at is newer
		// than the merge that created the alias (so syncApplyAbsent's replay
		// guard lets it through) and older than the delete — would fall through
		// to syncApplyAbsent, find no surviving near-duplicate to reinforce
		// (the canonical row is gone), and insert a fresh row, resurrecting the
		// memory under the alias id. Resolve the alias and take the more
		// restrictive (later) of the two tombstones.
		if canonID, _, ok, err := e.getSyncMerge(ctx, c, rec.ID); err != nil {
			return err
		} else if ok {
			if aliasTombAt, aliasHasTomb, err := e.getTombstone(ctx, c, canonID); err != nil {
				return err
			} else if aliasHasTomb && (!hasTomb || aliasTombAt > tombAt) {
				tombAt, hasTomb = aliasTombAt, aliasHasTomb
			}
		}

		switch {
		case hasTomb && tombAt >= rec.UpdatedAt:
			// A later (or equal) delete already wins; do not resurrect.
			outcome = SyncNoop
		default:
			local, exists, serr := loadLocalRowTx(ctx, c, rec.ID)
			switch {
			case serr != nil:
				err = serr
			case exists:
				outcome, err = e.syncApplyExisting(ctx, c, rec, local)
			default:
				outcome, canonID, err = e.syncApplyAbsent(ctx, c, rec, now)
			}
		}
		if err != nil {
			return err
		}
		if outcome != SyncNoop && afterApply != nil {
			return afterApply(c, outcome, canonID)
		}
		return nil
	})
	if err != nil {
		return SyncNoop, "", err
	}
	return outcome, canonID, nil
}

// localRow is the subset of an existing memories row SyncApply needs to decide
// LWW-overwrite vs. keep-local-but-merge-soft-signals.
type localRow struct {
	title, body, bugExtra string
	kind                  Kind
	updatedAt             int64
	confidence            float64
	reinforcementCount    int
	pinned                bool
	status                string
	supersedesID          string
	derived               feedbackDerived
	disputeArchived       bool
	archivedEpoch         int64
}

func votesFromWire(wv []syncwire.Vote) []SessionVote {
	if len(wv) == 0 {
		return nil
	}
	out := make([]SessionVote, 0, len(wv))
	for _, v := range wv {
		out = append(out, SessionVote{
			SessionID: v.SessionID,
			Verdict:   Verdict(v.Verdict),
			Reason:    v.Reason,
			At:        v.At,
		})
	}
	return out
}

type anchorClock struct {
	lastVerifiedAt int64
	updatedAt      int64
}

func (a anchorClock) primary() int64 {
	if a.lastVerifiedAt > 0 {
		return a.lastVerifiedAt
	}
	return a.updatedAt
}

// incomingAnchorWins reports whether incomingHash should replace localHash
// during peer sync when both are non-empty and unequal.
func incomingAnchorWins(localClk, incomingClk anchorClock, localHash, incomingHash string) bool {
	if incomingHash == "" || incomingHash == localHash {
		return false
	}
	if localHash == "" {
		return true
	}
	lp, ip := localClk.primary(), incomingClk.primary()
	if ip != lp {
		return ip > lp
	}
	if incomingClk.updatedAt != localClk.updatedAt {
		return incomingClk.updatedAt > localClk.updatedAt
	}
	// Commutative, associative tie-breaker for identical timestamps so all peers converge.
	return incomingHash > localHash
}

func mergeRefsTx(ctx context.Context, c store.Conn, id string, refs []syncwire.Ref, localClk, incomingClk anchorClock) (refsAdded, hashesChanged bool, err error) {
	for _, r := range refs {
		var localHash string
		err := c.QueryRowContext(ctx,
			`SELECT anchor_hash FROM memory_refs WHERE memory_id=? AND ref_type=? AND ref_value=?`,
			id, r.Type, r.Value).Scan(&localHash)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if _, err := c.ExecContext(ctx,
				`INSERT INTO memory_refs(memory_id, ref_type, ref_value, anchor_hash) VALUES (?,?,?,?)`,
				id, r.Type, r.Value, r.AnchorHash); err != nil {
				return false, false, err
			}
			refsAdded = true
		case err != nil:
			return false, false, err
		default:
			if incomingAnchorWins(localClk, incomingClk, localHash, r.AnchorHash) {
				if _, err := c.ExecContext(ctx,
					`UPDATE memory_refs SET anchor_hash=? WHERE memory_id=? AND ref_type=? AND ref_value=?`,
					r.AnchorHash, id, r.Type, r.Value); err != nil {
					return false, false, err
				}
				hashesChanged = true
			}
		}
	}
	return refsAdded, hashesChanged, nil
}

func updateFTSForStatus(ctx context.Context, e *Engine, c store.Conn, id, oldStatus, newStatus, searchText string, forceReindex bool) error {
	if newStatus != "active" {
		return e.lex.Delete(ctx, c, id)
	}
	if forceReindex || oldStatus != "active" {
		if err := e.lex.Delete(ctx, c, id); err != nil {
			return err
		}
		return e.lex.Index(ctx, c, id, searchText)
	}
	return nil
}

type existingMergeState struct {
	confidence         float64
	reinforcementCount int
	pinned             bool
	supersedesID       string
	finalStatus        string
	finalDA            bool
	archivedEpoch      int64
	derived            feedbackDerived
	refsChanged        bool
	votesChanged       bool
	mergedVotes        map[string]SessionVote
	changed            bool
}

func (e *Engine) computeExistingMergeState(ctx context.Context, c store.Conn, rec syncwire.Record, local localRow) (existingMergeState, error) {
	st := existingMergeState{
		confidence:         local.confidence,
		reinforcementCount: local.reinforcementCount,
		pinned:             local.pinned,
		supersedesID:       local.supersedesID,
		archivedEpoch:      local.archivedEpoch,
	}
	if c2 := clampConfidence(rec.Confidence); c2 > st.confidence {
		st.confidence, st.changed = c2, true
	}
	if rec.ReinforcementCount > st.reinforcementCount {
		st.reinforcementCount, st.changed = rec.ReinforcementCount, true
	}
	if rec.Pinned && !st.pinned {
		st.pinned, st.changed = true, true
	}
	if rec.SupersedesID != "" && (rec.UpdatedAt > local.updatedAt || st.supersedesID == "") && rec.SupersedesID != st.supersedesID {
		st.supersedesID, st.changed = rec.SupersedesID, true
	}

	incomingVotes, _ := mergeVotes(nil, votesFromWire(rec.Votes))
	incomingDerived := deriveFeedback(incomingVotes)
	localClk := anchorClock{lastVerifiedAt: local.derived.LastVerifiedAt, updatedAt: local.updatedAt}
	incomingClk := anchorClock{lastVerifiedAt: incomingDerived.LastVerifiedAt, updatedAt: rec.UpdatedAt}

	var hashesChanged bool
	var err error
	st.refsChanged, hashesChanged, err = mergeRefsTx(ctx, c, rec.ID, rec.Refs, localClk, incomingClk)
	if err != nil {
		return st, err
	}
	if st.refsChanged || hashesChanged {
		st.changed = true
	}

	localVotes, err := loadVotesTx(ctx, c, rec.ID)
	if err != nil {
		return st, err
	}
	st.mergedVotes, st.votesChanged = mergeVotes(localVotes, votesFromWire(rec.Votes))
	st.derived = deriveFeedback(st.mergedVotes)
	if st.votesChanged || st.derived != local.derived {
		st.changed = true
	}

	baseStatus, baseDA := resolveExistingBaseStatus(rec, local)
	st.finalStatus, st.finalDA = reconcileDisputeStatus(
		baseStatus, st.pinned, baseDA,
		st.derived.ActiveDisputeCount, DisputeArchiveThreshold(),
	)
	if st.finalStatus != local.status || st.finalDA != local.disputeArchived {
		st.changed = true
	}
	if local.status != "archived" && st.finalStatus == "archived" {
		epoch, err := getMetaInt(ctx, c, metaActivityEpoch, 1)
		if err != nil {
			return st, err
		}
		st.archivedEpoch = epoch
	} else if local.status == "archived" && st.finalStatus == "active" {
		st.archivedEpoch = 0
	}
	return st, nil
}

func resolveExistingBaseStatus(rec syncwire.Record, local localRow) (string, bool) {
	if rec.UpdatedAt <= local.updatedAt {
		return local.status, local.disputeArchived
	}
	baseStatus := rec.Status
	if baseStatus == "" {
		baseStatus = "active"
	}
	if baseStatus != "archived" {
		return baseStatus, false
	}
	return baseStatus, rec.DisputeArchived || (local.status == "archived" && local.disputeArchived && len(rec.Votes) == 0)
}

func (e *Engine) applyExistingContentUpdateTx(ctx context.Context, c store.Conn, rec syncwire.Record, local localRow, st existingMergeState) (SyncOutcome, error) {
	unionedRefs, err := e.loadRefsTx(ctx, c, rec.ID)
	if err != nil {
		return SyncNoop, err
	}
	searchText := NewMemory{Kind: local.kind, Title: rec.Title, Body: rec.Body, Refs: unionedRefs, Extra: rec.Extra}.searchText()
	set := shingleSet(rec.Body)
	bands := bandHashes(minHashSignature(set))
	sim := simHash64(set)
	extraJSON, err := marshalExtra(rec.Extra)
	if err != nil {
		return SyncNoop, err
	}
	if _, err := c.ExecContext(ctx,
		`UPDATE memories
		    SET title=?, body=?, search_text=?, status=?, superseded_by=?, supersedes_id=?, branch=?,
		        confidence=?, reinforcement_count=?, pinned=?, simhash=?, updated_at=?, extra=?,
		        upvote_count=?, noise_count=?, downvote_count=?, last_verified_at=?,
		        disputed_at=?, dispute_reason=?, active_dispute_count=?,
		        dispute_archived=?, archived_epoch=?
		  WHERE id=?`,
		rec.Title, rec.Body, searchText, st.finalStatus, nullStr(rec.SupersededBy), st.supersedesID, nullStr(rec.Branch),
		st.confidence, st.reinforcementCount, boolToInt(st.pinned), int64(sim), rec.UpdatedAt, extraJSON,
		st.derived.UpvoteCount, st.derived.NoiseCount, st.derived.DownvoteCount, st.derived.LastVerifiedAt,
		st.derived.DisputedAt, st.derived.DisputeReason, st.derived.ActiveDisputeCount,
		boolToInt(st.finalDA), st.archivedEpoch, rec.ID,
	); err != nil {
		return SyncNoop, err
	}
	if err := e.rewriteMinhash(ctx, c, rec.ID, bands); err != nil {
		return SyncNoop, err
	}
	if err := updateFTSForStatus(ctx, e, c, rec.ID, local.status, st.finalStatus, searchText, true); err != nil {
		return SyncNoop, err
	}
	return SyncUpdated, nil
}

func (e *Engine) applyExistingMetadataUpdateTx(ctx context.Context, c store.Conn, rec syncwire.Record, local localRow, st existingMergeState) (SyncOutcome, error) {
	var searchText string
	if st.refsChanged || (st.finalStatus == "active" && local.status != "active") {
		unionedRefs, err := e.loadRefsTx(ctx, c, rec.ID)
		if err != nil {
			return SyncNoop, err
		}
		searchText = memtext.Extend(BuildSearchText(local.title, local.body, unionedRefs), memtext.Cause(local.bugExtra))
	}
	if searchText != "" {
		if _, err := c.ExecContext(ctx,
			`UPDATE memories
			    SET search_text=?, status=?, supersedes_id=?, confidence=?, reinforcement_count=?, pinned=?,
			        upvote_count=?, noise_count=?, downvote_count=?, last_verified_at=?,
			        disputed_at=?, dispute_reason=?, active_dispute_count=?,
			        dispute_archived=?, archived_epoch=?
			  WHERE id=?`,
			searchText, st.finalStatus, st.supersedesID, st.confidence, st.reinforcementCount, boolToInt(st.pinned),
			st.derived.UpvoteCount, st.derived.NoiseCount, st.derived.DownvoteCount, st.derived.LastVerifiedAt,
			st.derived.DisputedAt, st.derived.DisputeReason, st.derived.ActiveDisputeCount,
			boolToInt(st.finalDA), st.archivedEpoch, rec.ID); err != nil {
			return SyncNoop, err
		}
	} else {
		if _, err := c.ExecContext(ctx,
			`UPDATE memories
			    SET status=?, supersedes_id=?, confidence=?, reinforcement_count=?, pinned=?,
			        upvote_count=?, noise_count=?, downvote_count=?, last_verified_at=?,
			        disputed_at=?, dispute_reason=?, active_dispute_count=?,
			        dispute_archived=?, archived_epoch=?
			  WHERE id=?`,
			st.finalStatus, st.supersedesID, st.confidence, st.reinforcementCount, boolToInt(st.pinned),
			st.derived.UpvoteCount, st.derived.NoiseCount, st.derived.DownvoteCount, st.derived.LastVerifiedAt,
			st.derived.DisputedAt, st.derived.DisputeReason, st.derived.ActiveDisputeCount,
			boolToInt(st.finalDA), st.archivedEpoch, rec.ID); err != nil {
			return SyncNoop, err
		}
	}
	if err := updateFTSForStatus(ctx, e, c, rec.ID, local.status, st.finalStatus, searchText, st.refsChanged); err != nil {
		return SyncNoop, err
	}
	return SyncUpdated, nil
}

// syncApplyExisting merges rec into the local row at rec.ID (already
// confirmed to exist). Refs are always unioned; confidence/reinforcement/pinned
// always take the MAX of local and incoming; votes merge via per-session LWW.
func (e *Engine) syncApplyExisting(ctx context.Context, c store.Conn, rec syncwire.Record, local localRow) (SyncOutcome, error) {
	st, err := e.computeExistingMergeState(ctx, c, rec, local)
	if err != nil {
		return SyncNoop, err
	}
	if rec.UpdatedAt <= local.updatedAt && !st.changed {
		return SyncNoop, nil
	}
	if st.votesChanged {
		if err := writeVotesTx(ctx, c, rec.ID, st.mergedVotes); err != nil {
			return SyncNoop, err
		}
	}
	if rec.UpdatedAt > local.updatedAt {
		return e.applyExistingContentUpdateTx(ctx, c, rec, local, st)
	}
	return e.applyExistingMetadataUpdateTx(ctx, c, rec, local, st)
}

func (e *Engine) mergeCanonicalRefsAndReinforceTx(ctx context.Context, c store.Conn, targetID string, rec syncwire.Record, nm NewMemory, curLastVerifiedAt, curUpdatedAt int64, doReinforce bool, now int64) (changed, refsChanged bool, err error) {
	incomingVotes, _ := mergeVotes(nil, votesFromWire(rec.Votes))
	incomingDerived := deriveFeedback(incomingVotes)
	localClk := anchorClock{lastVerifiedAt: curLastVerifiedAt, updatedAt: curUpdatedAt}
	incomingClk := anchorClock{lastVerifiedAt: incomingDerived.LastVerifiedAt, updatedAt: rec.UpdatedAt}

	refsChanged, hashesChanged, err := mergeRefsTx(ctx, c, targetID, rec.Refs, localClk, incomingClk)
	if err != nil {
		return false, false, err
	}
	changed = refsChanged || hashesChanged
	if doReinforce {
		changed = true
		if err := e.reinforce(ctx, c, targetID, nm, now); err != nil {
			return false, false, err
		}
	}
	return changed, refsChanged, nil
}

// mergeIntoCanonicalTx merges rec's refs, soft signals, and votes onto an
// existing canonical row (either via near-duplicate reinforce or an alias
// replay/vote update). It returns (changed, finalStatus, err).
func (e *Engine) mergeIntoCanonicalTx(ctx context.Context, c store.Conn, targetID string, rec syncwire.Record, nm NewMemory, doReinforce bool, now int64) (bool, error) {
	var title, body, curStatus, bugExtra string
	var curPinnedInt, curDAInt int
	var curConf float64
	var curUpdatedAt, curArchivedEpoch int64
	var curDerived feedbackDerived
	if err := c.QueryRowContext(ctx,
		`SELECT title, body, CASE WHEN kind='bug' THEN extra ELSE '' END,
                status, pinned, confidence, updated_at, dispute_archived, archived_epoch,
		        upvote_count, noise_count, downvote_count, last_verified_at,
		        disputed_at, dispute_reason, active_dispute_count
		   FROM memories WHERE id = ?`, targetID).Scan(
		&title, &body, &bugExtra, &curStatus, &curPinnedInt, &curConf, &curUpdatedAt, &curDAInt, &curArchivedEpoch,
		&curDerived.UpvoteCount, &curDerived.NoiseCount, &curDerived.DownvoteCount,
		&curDerived.LastVerifiedAt, &curDerived.DisputedAt, &curDerived.DisputeReason,
		&curDerived.ActiveDisputeCount); err != nil {
		return false, err
	}
	curPinned := curPinnedInt != 0
	curDA := curDAInt != 0

	changed, refsChanged, err := e.mergeCanonicalRefsAndReinforceTx(ctx, c, targetID, rec, nm, curDerived.LastVerifiedAt, curUpdatedAt, doReinforce, now)
	if err != nil {
		return false, err
	}

	newPinned := curPinned || rec.Pinned
	if newPinned != curPinned {
		changed = true
	}
	newConf := curConf
	if doReinforce {
		newConf = min(1.0, curConf+0.1)
	}
	if c2 := clampConfidence(rec.Confidence); c2 > newConf {
		newConf, changed = c2, true
	}

	localVotes, err := loadVotesTx(ctx, c, targetID)
	if err != nil {
		return false, err
	}
	mergedVotes, votesChanged := mergeVotes(localVotes, votesFromWire(rec.Votes))
	derived := deriveFeedback(mergedVotes)
	if votesChanged || derived != curDerived {
		changed = true
	}

	finalStatus, finalDA := reconcileDisputeStatus(curStatus, newPinned, curDA, derived.ActiveDisputeCount, DisputeArchiveThreshold())
	if finalStatus != curStatus || finalDA != curDA {
		changed = true
	}

	if !changed {
		return false, nil
	}

	if votesChanged {
		if err := writeVotesTx(ctx, c, targetID, mergedVotes); err != nil {
			return false, err
		}
	}

	newArchivedEpoch := curArchivedEpoch
	if curStatus != "archived" && finalStatus == "archived" {
		epoch, err := getMetaInt(ctx, c, metaActivityEpoch, 1)
		if err != nil {
			return false, err
		}
		newArchivedEpoch = epoch
	} else if curStatus == "archived" && finalStatus == "active" {
		newArchivedEpoch = 0
	}

	var searchText string
	if refsChanged || (finalStatus == "active" && curStatus != "active") {
		unionedRefs, err := e.loadRefsTx(ctx, c, targetID)
		if err != nil {
			return false, err
		}
		searchText = memtext.Extend(BuildSearchText(title, body, unionedRefs), memtext.Cause(bugExtra))
	}
	if searchText != "" {
		if _, err := c.ExecContext(ctx,
			`UPDATE memories
			    SET search_text=?, pinned=?, confidence=?, status=?, dispute_archived=?, archived_epoch=?,
			        upvote_count=?, noise_count=?, downvote_count=?, last_verified_at=?,
			        disputed_at=?, dispute_reason=?, active_dispute_count=?
			  WHERE id=?`,
			searchText, boolToInt(newPinned), newConf, finalStatus, boolToInt(finalDA), newArchivedEpoch,
			derived.UpvoteCount, derived.NoiseCount, derived.DownvoteCount, derived.LastVerifiedAt,
			derived.DisputedAt, derived.DisputeReason, derived.ActiveDisputeCount, targetID); err != nil {
			return false, err
		}
	} else {
		if _, err := c.ExecContext(ctx,
			`UPDATE memories
			    SET pinned=?, confidence=?, status=?, dispute_archived=?, archived_epoch=?,
			        upvote_count=?, noise_count=?, downvote_count=?, last_verified_at=?,
			        disputed_at=?, dispute_reason=?, active_dispute_count=?
			  WHERE id=?`,
			boolToInt(newPinned), newConf, finalStatus, boolToInt(finalDA), newArchivedEpoch,
			derived.UpvoteCount, derived.NoiseCount, derived.DownvoteCount, derived.LastVerifiedAt,
			derived.DisputedAt, derived.DisputeReason, derived.ActiveDisputeCount, targetID); err != nil {
			return false, err
		}
	}

	if err := updateFTSForStatus(ctx, e, c, targetID, curStatus, finalStatus, searchText, refsChanged); err != nil {
		return false, err
	}
	return true, nil
}

func loadLocalRowTx(ctx context.Context, c store.Conn, id string) (localRow, bool, error) {
	var local localRow
	var pinnedInt, daInt int
	err := c.QueryRowContext(ctx,
		`SELECT title, body, kind, CASE WHEN kind='bug' THEN extra ELSE '' END,
                updated_at, confidence, reinforcement_count, pinned, status,
		        supersedes_id, upvote_count, noise_count, downvote_count,
		        last_verified_at, disputed_at, dispute_reason, active_dispute_count,
		        dispute_archived, archived_epoch
		   FROM memories WHERE id=?`, id).
		Scan(&local.title, &local.body, &local.kind, &local.bugExtra, &local.updatedAt, &local.confidence,
			&local.reinforcementCount, &pinnedInt, &local.status,
			&local.supersedesID, &local.derived.UpvoteCount, &local.derived.NoiseCount,
			&local.derived.DownvoteCount, &local.derived.LastVerifiedAt,
			&local.derived.DisputedAt, &local.derived.DisputeReason,
			&local.derived.ActiveDisputeCount, &daInt, &local.archivedEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return localRow{}, false, nil
	}
	if err != nil {
		return localRow{}, false, err
	}
	local.pinned = pinnedInt != 0
	local.disputeArchived = daInt != 0
	return local, true, nil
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
		if rec.SupersedesID != "" {
			return false, SyncNoop, "", nil
		}
		if _, err := e.mergeIntoCanonicalTx(ctx, c, canonID, rec, nm, true, now); err != nil {
			return false, SyncNoop, "", err
		}
		if err := e.upsertSyncMerge(ctx, c, rec.ID, canonID, rec.UpdatedAt); err != nil {
			return false, SyncNoop, "", err
		}
		return true, SyncReinforced, canonID, nil
	case (incomingStatus == "active" && rec.UpdatedAt <= mergedAt) || (incomingStatus == "archived" && rec.DisputeArchived):
		changed, err := e.mergeIntoCanonicalTx(ctx, c, canonID, rec, nm, false, now)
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
		outcome, err = e.syncApplyExisting(ctx, c, mapped, local)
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
		candID, found, _, err := e.findNearDup(ctx, c, nm.Kind, bands, set, nil, true)
		if err != nil {
			return SyncNoop, "", err
		}
		if found {
			if _, err := e.mergeIntoCanonicalTx(ctx, c, candID, rec, nm, true, now); err != nil {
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

// tombstoneCovers reports whether a tombstone on id — or on the canonical id
// that id was previously near-dup-merged into via memory_sync_merges — exists
// at deleted_at >= clock. It mirrors SyncApplyTx's non-deleted resurrection
// guard (lines 109-134 above) so ImportMemory's legacy committed-snapshot path
// cannot reinsert a memory that HTTP sync has already forgotten elsewhere.
func (e *Engine) tombstoneCovers(ctx context.Context, c store.Conn, id string, clock int64) (bool, error) {
	tombAt, hasTomb, err := e.getTombstone(ctx, c, id)
	if err != nil {
		return false, err
	}
	if canonID, _, ok, err := e.getSyncMerge(ctx, c, id); err != nil {
		return false, err
	} else if ok {
		if aliasTombAt, aliasHasTomb, err := e.getTombstone(ctx, c, canonID); err != nil {
			return false, err
		} else if aliasHasTomb && (!hasTomb || aliasTombAt > tombAt) {
			tombAt, hasTomb = aliasTombAt, aliasHasTomb
		}
	}
	return hasTomb && tombAt >= clock, nil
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
	for b := 0; b < lshBands; b++ {
		if _, err := c.ExecContext(ctx,
			`INSERT INTO memory_minhash(memory_id, band, hash) VALUES (?,?,?)`,
			id, b, int64(bands[b])); err != nil {
			return err
		}
	}
	return nil
}

// loadRefsTx reads id's current ref set on c (the same open transaction that
// just unioned incoming refs into memory_refs via INSERT OR IGNORE), so a
// search_text rebuild sees local ∪ incoming refs rather than only one side.
func (e *Engine) loadRefsTx(ctx context.Context, c store.Conn, id string) ([]Ref, error) {
	rows, err := c.QueryContext(ctx, `SELECT ref_type, ref_value, anchor_hash FROM memory_refs WHERE memory_id = ?`, id)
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

// ToWireRecord converts a stored Record to its wire shape, for the pull/push
// read paths (PendingPush and the sync server's changes handler).
func ToWireRecord(r *Record) syncwire.Record {
	refs := make([]syncwire.Ref, 0, len(r.Refs))
	for _, ref := range r.Refs {
		refs = append(refs, syncwire.Ref{Type: string(ref.Type), Value: ref.Value, AnchorHash: ref.AnchorHash})
	}
	var votes []syncwire.Vote
	if len(r.Votes) > 0 {
		votes = make([]syncwire.Vote, 0, len(r.Votes))
		for _, v := range r.Votes {
			votes = append(votes, syncwire.Vote{
				SessionID: v.SessionID,
				Verdict:   string(v.Verdict),
				Reason:    v.Reason,
				At:        v.At,
			})
		}
	}
	return syncwire.Record{
		ID: r.ID, Kind: string(r.Kind), Title: r.Title, Body: r.Body, Refs: refs,
		Branch: r.Branch, Author: r.Author, Source: r.Source,
		Confidence: r.Confidence, ReinforcementCount: r.ReinforcementCount, Pinned: r.Pinned,
		Status: r.Status, SupersededBy: r.SupersededBy, SupersedesID: r.SupersedesID,
		Votes: votes, DisputeArchived: r.DisputeArchived, Extra: r.Extra,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// markDirty records id as having a locally-authored change not yet confirmed
// pushed. It is called ONLY from local-authoring write paths (Record, Rate,
// ImportMemory, the dedup merge's canonical bump) — never from SyncApply.
func (e *Engine) markDirty(ctx context.Context, c store.Conn, id string, updatedAt int64) error {
	_, err := c.ExecContext(ctx,
		`INSERT INTO memory_sync_outbox(memory_id, updated_at) VALUES (?,?)
		 ON CONFLICT(memory_id) DO UPDATE SET updated_at = MAX(memory_sync_outbox.updated_at + 1, excluded.updated_at)`,
		id, updatedAt)
	return err
}

// IDVersion pairs a memory id with the outbox/tombstone version it was read
// at (memory_sync_outbox.updated_at, or memory_tombstones.deleted_at). Both
// ClearPushed and MarkTombstonesPushed require these rather than bare ids so
// they can guard against a push race: a long-lived `recarto serve` process
// can have a write land on id X (re-dirtying it, or re-tombstoning it — see
// upsertTombstone) WHILE an earlier push of X's outbox/tombstone snapshot is
// still in flight over HTTP. If the clear/mark-pushed step only matched on
// id, it would delete/flag the NEW row that arrived after the snapshot was
// taken, silently dropping a locally-authored change that was never actually
// sent. Matching "id AND version <= the version that was actually pushed"
// makes the clear a no-op whenever a newer write raced ahead of it, leaving
// that newer version queued for the next cycle instead.
type IDVersion struct {
	ID      string
	Version int64
}

// PendingPushItem is one PendingPush result: the wire record ready to POST,
// paired with the memory_sync_outbox version it was read at (for ClearPushed).
type PendingPushItem struct {
	Record  syncwire.Record
	Version int64
}

// pendingPushSQL joins memories to memory_sync_outbox so a row's content and
// its outbox version are read from the SAME query — a single SQL statement
// executes against one consistent read snapshot, unlike two separate
// queries (the memory row, then the outbox version), which left a window for
// a concurrent write to land in between and pair stale content with a newer
// version (or vice versa). See PendingPush for why that pairing matters.
const pendingPushSQL = `
SELECT m.id, m.kind, m.title, m.body, m.search_text, m.created_at, m.updated_at,
       COALESCE(m.branch,''), COALESCE(m.worktree,''), m.author, m.source, m.confidence,
       m.reinforcement_count, m.pinned, m.status, COALESCE(m.superseded_by,''), m.simhash, m.extra,
       m.supersedes_id, m.dispute_archived, o.updated_at
  FROM memories m JOIN memory_sync_outbox o ON o.memory_id = m.id`

func (e *Engine) PendingPush(ctx context.Context) ([]PendingPushItem, error) {
	tx, err := e.st.DB.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx, pendingPushSQL)
	if err != nil {
		return nil, err
	}
	var recs []*Record
	var versions []int64
	for rows.Next() {
		var r Record
		var kind, status, extra string
		var sim int64
		var pinned, da int
		var version int64
		if err := rows.Scan(&r.ID, &kind, &r.Title, &r.Body, &r.SearchText,
			&r.CreatedAt, &r.UpdatedAt, &r.Branch, &r.Worktree, &r.Author, &r.Source,
			&r.Confidence, &r.ReinforcementCount, &pinned, &status, &r.SupersededBy,
			&sim, &extra, &r.SupersedesID, &da, &version); err != nil {
			rows.Close()
			return nil, err
		}
		r.Kind = Kind(kind)
		r.Status = status
		r.Pinned = pinned != 0
		r.DisputeArchived = da != 0
		r.SimHash = uint64(sim)
		if extra != "" && extra != "{}" {
			_ = json.Unmarshal([]byte(extra), &r.Extra)
		}
		recs = append(recs, &r)
		versions = append(versions, version)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()

	for _, r := range recs {
		refs, err := e.loadRefsTx(ctx, tx, r.ID)
		if err != nil {
			return nil, err
		}
		r.Refs = refs
		votes, err := loadVotesTx(ctx, tx, r.ID)
		if err != nil {
			return nil, err
		}
		r.Votes = sortedVotes(votes)
	}

	out := make([]PendingPushItem, len(recs))
	for i, r := range recs {
		out[i] = PendingPushItem{Record: ToWireRecord(r), Version: versions[i]}
	}
	return out, nil
}

// ClearPushed removes an outbox entry after a confirmed push, but ONLY when
// the outbox row's version has not advanced past what was actually pushed
// (see IDVersion) — a race guard against a write landing on the same id while
// the push that read versions was still in flight.
func (e *Engine) ClearPushed(ctx context.Context, versions []IDVersion) error {
	if len(versions) == 0 {
		return nil
	}
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		for _, v := range versions {
			if _, err := c.ExecContext(ctx,
				`DELETE FROM memory_sync_outbox WHERE memory_id=? AND updated_at<=?`,
				v.ID, v.Version); err != nil {
				return err
			}
		}
		return nil
	})
}

// PendingTombstones returns locally-authored deletes (memory_tombstones rows
// with pushed=0) as wire tombstone records ready to push. Each record's
// UpdatedAt IS the tombstone's version (deleted_at) — MarkTombstonesPushed
// expects it back unchanged as the guard version.
func (e *Engine) PendingTombstones(ctx context.Context) ([]syncwire.Record, error) {
	rows, err := e.st.DB.QueryContext(ctx,
		`SELECT id, deleted_at FROM memory_tombstones WHERE pushed=0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []syncwire.Record
	for rows.Next() {
		var id string
		var at int64
		if err := rows.Scan(&id, &at); err != nil {
			return nil, err
		}
		out = append(out, syncwire.Record{ID: id, Deleted: true, UpdatedAt: at})
	}
	return out, rows.Err()
}

// MarkTombstonesPushed flips pushed=1 after a confirmed push, but ONLY when
// the tombstone's deleted_at has not advanced past the version that was
// actually pushed (see IDVersion) — guards against a newer local delete (or a
// remote tombstone learned via a concurrent Pull) racing an in-flight push of
// an older tombstone for the same id.
func (e *Engine) MarkTombstonesPushed(ctx context.Context, versions []IDVersion) error {
	if len(versions) == 0 {
		return nil
	}
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		for _, v := range versions {
			if _, err := c.ExecContext(ctx,
				`UPDATE memory_tombstones SET pushed=1 WHERE id=? AND deleted_at<=?`,
				v.ID, v.Version); err != nil {
				return err
			}
		}
		return nil
	})
}
