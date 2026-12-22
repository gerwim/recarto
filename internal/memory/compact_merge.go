package memory

import (
	"cmp"
	"context"
	"slices"

	"github.com/gerwim/recarto/internal/store"
)

type memoryMerge struct {
	canonical  *candidate
	duplicates []*candidate
	refs       []Ref
	votes      map[string]SessionVote
	feedback   feedbackDerived
	disputed   bool
}

func mergeEvidence(ctx context.Context, c store.Conn, groups []*memoryMerge) (map[string]*Record, error) {
	records := map[string]*Record{}
	var rows []*Record
	add := func(id string) {
		r := &Record{ID: id}
		records[id] = r
		rows = append(rows, r)
	}
	for _, group := range groups {
		add(group.canonical.id)
		for _, row := range group.duplicates {
			add(row.id)
		}
	}
	if err := loadRefs(ctx, c, rows); err != nil {
		return nil, err
	}
	if err := loadVotes(ctx, c, rows); err != nil {
		return nil, err
	}
	return records, nil
}

// Select every anchor with its own clock. A later vote on one file should
// not cause a stale hash for an unrelated file to win the merge.
type savedAnchor struct {
	ref   Ref
	clock anchorClock
}

func (group *memoryMerge) combine(records map[string]*Record, now int64) {
	type key struct {
		kind  RefType
		value string
	}
	anchors := map[key]savedAnchor{}
	var votes []SessionVote
	collect := func(row *candidate) {
		r := records[row.id]
		votes = append(votes, r.Votes...)
		clock := anchorClock{lastVerifiedAt: row.lastVerifiedAt, updatedAt: row.updatedAt}
		for _, ref := range r.Refs {
			k := key{ref.Type, ref.Value}
			old, ok := anchors[k]
			if !ok || preferAnchor(clock, old.clock, ref.AnchorHash, old.ref.AnchorHash) {
				anchors[k] = savedAnchor{ref, clock}
			}
		}
	}
	w := group.canonical
	collect(w)
	for _, other := range group.duplicates {
		collect(other)
		w.reinforcement += other.reinforcement + 1
		w.recallCount += other.recallCount
		w.lastUsedEpoch = max(w.lastUsedEpoch, other.lastUsedEpoch)
		w.confidence = max(w.confidence, other.confidence)
		w.updatedAt = max(w.updatedAt, other.updatedAt)
	}
	w.updatedAt = max(now, w.updatedAt+1)
	for _, anchor := range anchors {
		group.refs = append(group.refs, anchor.ref)
	}
	slices.SortFunc(group.refs, func(a, b Ref) int { return cmp.Or(cmp.Compare(a.Type, b.Type), cmp.Compare(a.Value, b.Value)) })
	group.votes, _ = mergeVotes(nil, votes)
	group.feedback = deriveFeedback(group.votes)
	w.lastVerifiedAt = group.feedback.LastVerifiedAt
	w.upvoteCount = group.feedback.UpvoteCount
	w.noiseCount = group.feedback.NoiseCount
	_, group.disputed = reconcileDisputeStatus("active", w.pinned, false, group.feedback.ActiveDisputeCount, DisputeArchiveThreshold())
}

// When equal hashes have different clocks, keep the newer clock for
// comparison against any third version.
func preferAnchor(incoming, current anchorClock, newHash, oldHash string) bool {
	if newHash == oldHash {
		return cmp.Or(cmp.Compare(incoming.primary(), current.primary()), cmp.Compare(incoming.updatedAt, current.updatedAt)) > 0
	}
	return incomingAnchorWins(current, incoming, oldHash, newHash)
}

func (e *Engine) applyDedup(ctx context.Context, c store.Conn, plan dedupPlan, epoch, now int64) error {
	var inactive []string
	for _, group := range plan.merges {
		ids := make([]string, len(group.duplicates))
		for i, dup := range group.duplicates {
			ids[i] = dup.id
		}
		id := group.canonical.id
		// Record the original clocks before marking the duplicate rows as
		// superseded. Their identities must outlive the next garbage collection.
		if err := execIn(ctx, c, `INSERT INTO memory_sync_merges(id,canonical_id,updated_at)
       SELECT id,?,updated_at FROM memories WHERE id IN (%s)
       ON CONFLICT(id) DO UPDATE SET canonical_id=excluded.canonical_id,
        updated_at=MAX(memory_sync_merges.updated_at,excluded.updated_at)`, ids, id); err != nil {
			return err
		}
		if err := execIn(ctx, c, `UPDATE memories
     SET status='superseded',superseded_by=?,updated_at=MAX(updated_at+1,?)
     WHERE id IN (%s) AND status='active'`, ids, id, now); err != nil {
			return err
		}
		// Keep the original identities of earlier snapshot or HTTP merges
		// attached to the retained record after superseded rows are collected.
		if err := execIn(ctx, c, `UPDATE memory_sync_merges SET canonical_id=? WHERE canonical_id IN (%s)`, ids, id); err != nil {
			return err
		}
		if err := e.saveMerge(ctx, c, group, epoch); err != nil {
			return err
		}
		inactive = append(inactive, ids...)
		if group.disputed {
			inactive = append(inactive, id)
		}
	}
	if err := e.deleteLexical(ctx, c, inactive); err != nil {
		return err
	}
	return setMetaStr(ctx, c, metaDedupCursor, plan.cursor)
}

func (e *Engine) saveMerge(ctx context.Context, c store.Conn, group *memoryMerge, epoch int64) error {
	w := group.canonical
	for _, ref := range group.refs {
		if _, err := c.ExecContext(ctx, `INSERT INTO memory_refs(memory_id,ref_type,ref_value,anchor_hash)
   VALUES(?,?,?,?) ON CONFLICT(memory_id,ref_type,ref_value) DO UPDATE SET
   anchor_hash=excluded.anchor_hash WHERE anchor_hash<>excluded.anchor_hash`, w.id, ref.Type, ref.Value, ref.AnchorHash); err != nil {
			return err
		}
	}
	if len(group.refs) > 0 {
		if err := e.refreshRefIndex(ctx, c, w.id); err != nil {
			return err
		}
	}
	if err := writeVotesTx(ctx, c, w.id, group.votes); err != nil {
		return err
	}
	status := "active"
	var archived int64
	if group.disputed {
		status, archived = "archived", epoch
	}
	d := group.feedback
	if _, err := c.ExecContext(ctx, `UPDATE memories
    SET reinforcement_count=?,confidence=?,updated_at=?,recall_count=?,last_used_epoch=?,
        upvote_count=?,noise_count=?,downvote_count=?,last_verified_at=?,
        disputed_at=?,dispute_reason=?,active_dispute_count=?,
        status=?,archived_epoch=?,dispute_archived=?
    WHERE id=? AND status='active'`,
		w.reinforcement, w.confidence, w.updatedAt, w.recallCount, w.lastUsedEpoch,
		d.UpvoteCount, d.NoiseCount, d.DownvoteCount, d.LastVerifiedAt,
		d.DisputedAt, d.DisputeReason, d.ActiveDisputeCount,
		status, archived, group.disputed, w.id); err != nil {
		return err
	}
	return e.markDirty(ctx, c, w.id, w.updatedAt)
}
