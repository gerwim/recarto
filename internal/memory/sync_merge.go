package memory

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// localRow is the subset of an existing memories row SyncApply needs to decide
// LWW-overwrite vs. keep-local-but-merge-soft-signals.
type localRow struct {
	id                            string
	title, body, branch, bugExtra string
	kind                          Kind
	updatedAt                     int64
	confidence                    float64
	reinforcementCount            int
	pinned                        bool
	status                        string
	supersedesID                  string
	derived                       feedbackDerived
	disputeArchived               bool
	archivedEpoch                 int64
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
	updatedAt          int64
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
		updatedAt:          local.updatedAt,
		confidence:         local.confidence,
		reinforcementCount: local.reinforcementCount,
		pinned:             local.pinned,
		supersedesID:       local.supersedesID,
		archivedEpoch:      local.archivedEpoch,
	}
	if c2 := clampConfidence(rec.Confidence); c2 > st.confidence {
		st.confidence, st.changed = c2, true
	}
	if rec.ID == local.id && rec.ReinforcementCount > st.reinforcementCount {
		st.reinforcementCount, st.changed = rec.ReinforcementCount, true
	}
	if rec.Pinned && !st.pinned {
		st.pinned, st.changed = true, true
	}
	if rec.ID == local.id && rec.SupersedesID != "" && (rec.UpdatedAt > local.updatedAt || st.supersedesID == "") && rec.SupersedesID != st.supersedesID {
		st.supersedesID, st.changed = rec.SupersedesID, true
	}

	incomingVotes, _ := mergeVotes(nil, votesFromWire(rec.Votes))
	incomingDerived := deriveFeedback(incomingVotes)
	localClk := anchorClock{lastVerifiedAt: local.derived.LastVerifiedAt, updatedAt: local.updatedAt}
	incomingClk := anchorClock{lastVerifiedAt: incomingDerived.LastVerifiedAt, updatedAt: rec.UpdatedAt}

	var hashesChanged bool
	var err error
	st.refsChanged, hashesChanged, err = mergeRefsTx(ctx, c, local.id, rec.Refs, localClk, incomingClk)
	if err != nil {
		return st, err
	}
	if st.refsChanged || hashesChanged {
		st.changed = true
	}

	localVotes, err := loadVotesTx(ctx, c, local.id)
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

// Peers may fold the same two identities in opposite directions. A link
// back to the local winner can contribute feedback, but must never hide
// that winner or overwrite it with its own obsolete copy.
func (local localRow) replacedBy(rec syncwire.Record) bool {
	return rec.ID == local.id && rec.UpdatedAt > local.updatedAt &&
		(rec.Status != "superseded" || rec.SupersededBy != local.id)
}

func resolveExistingBaseStatus(rec syncwire.Record, local localRow) (string, bool) {
	if !local.replacedBy(rec) {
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

func (e *Engine) applyExistingMetadataUpdateTx(ctx context.Context, c store.Conn, local localRow, st existingMergeState) (SyncOutcome, error) {
	var text sql.NullString
	if st.refsChanged || (st.finalStatus == "active" && local.status != "active") {
		searchText, err := e.searchTextWithRefs(ctx, c, local.id, local.title, local.body, local.bugExtra)
		if err != nil {
			return SyncNoop, err
		}
		text = sql.NullString{String: searchText, Valid: true}
	}
	if _, err := c.ExecContext(ctx,
		`UPDATE memories
		    SET search_text=COALESCE(?,search_text), status=?, supersedes_id=?,
		        confidence=?, reinforcement_count=?, pinned=?, updated_at=?,
		        upvote_count=?, noise_count=?, downvote_count=?, last_verified_at=?,
		        disputed_at=?, dispute_reason=?, active_dispute_count=?,
		        dispute_archived=?, archived_epoch=?
		  WHERE id=?`,
		text, st.finalStatus, st.supersedesID, st.confidence, st.reinforcementCount, boolToInt(st.pinned), st.updatedAt,
		st.derived.UpvoteCount, st.derived.NoiseCount, st.derived.DownvoteCount, st.derived.LastVerifiedAt,
		st.derived.DisputedAt, st.derived.DisputeReason, st.derived.ActiveDisputeCount,
		boolToInt(st.finalDA), st.archivedEpoch, local.id); err != nil {
		return SyncNoop, err
	}
	if err := updateFTSForStatus(ctx, e, c, local.id, local.status, st.finalStatus, text.String, st.refsChanged); err != nil {
		return SyncNoop, err
	}
	return SyncUpdated, nil
}

// syncApplyExisting merges refs, votes, pins and confidence for both original
// IDs and their aliases. Only a newer version of the same ID replaces content.
// An independently authored alias can contribute one reinforcement per version.
func (e *Engine) syncApplyExisting(ctx context.Context, c store.Conn, rec syncwire.Record, local localRow, reinforce bool, now int64) (SyncOutcome, error) {
	st, err := e.computeExistingMergeState(ctx, c, rec, local)
	if err != nil {
		return SyncNoop, err
	}
	if reinforce {
		st.reinforcementCount++
		st.confidence = max(st.confidence, min(1.0, local.confidence+0.1))
		st.updatedAt = max(local.updatedAt, now)
		st.changed = true
	}

	replace := local.replacedBy(rec)
	if !replace && !st.changed {
		return SyncNoop, nil
	}
	if st.votesChanged {
		if err := writeVotesTx(ctx, c, local.id, st.mergedVotes); err != nil {
			return SyncNoop, err
		}
	}
	if replace {
		return e.applyExistingContentUpdateTx(ctx, c, rec, local, st)
	}
	return e.applyExistingMetadataUpdateTx(ctx, c, local, st)
}

func loadLocalRowTx(ctx context.Context, c store.Conn, id string) (localRow, bool, error) {
	local := localRow{id: id}
	var pinnedInt, daInt int
	err := c.QueryRowContext(ctx,
		`SELECT title, body, COALESCE(branch,''), kind, CASE WHEN kind='bug' THEN extra ELSE '' END,
                updated_at, confidence, reinforcement_count, pinned, status,
		        supersedes_id, upvote_count, noise_count, downvote_count,
		        last_verified_at, disputed_at, dispute_reason, active_dispute_count,
		        dispute_archived, archived_epoch
		   FROM memories WHERE id=?`, id).
		Scan(&local.title, &local.body, &local.branch, &local.kind, &local.bugExtra, &local.updatedAt, &local.confidence,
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
