package memory

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/store"
)

// Verdict enumerates the feedback verdicts for a memory.
type Verdict string

const (
	VerdictVerified  Verdict = "verified"
	VerdictNoisy     Verdict = "noisy"
	VerdictOutdated  Verdict = "outdated"
	VerdictIncorrect Verdict = "incorrect"
)

// Valid reports whether v is a supported feedback verdict.
func (v Verdict) Valid() bool {
	switch v {
	case VerdictVerified, VerdictNoisy, VerdictOutdated, VerdictIncorrect:
		return true
	}
	return false
}

// IsDispute reports whether v disputes the memory's accuracy or currency.
func (v Verdict) IsDispute() bool {
	return v == VerdictOutdated || v == VerdictIncorrect
}

// SessionVote is one session's latest feedback entry for a memory.
type SessionVote struct {
	SessionID string
	Verdict   Verdict
	Reason    string
	At        int64 // unix ms
}

// RateAction describes the outcome of Engine.Rate.
type RateAction string

const (
	RateActionVerified     RateAction = "verified"
	RateActionNoisy        RateAction = "noisy"
	RateActionDisputed     RateAction = "disputed"
	RateActionAutoArchived RateAction = "auto_archived"
	RateActionRestored     RateAction = "restored"
	RateActionSuperseded   RateAction = "superseded"
	RateActionUnchanged    RateAction = "unchanged"
	RateActionNotFound     RateAction = "not_found"
)

// RateReplacement describes an inline replacement memory supplied with an
// outdated or incorrect verdict.
type RateReplacement struct {
	Body        string
	Title       string
	Kind        Kind   // "" inherits target's kind
	Refs        []Ref  // used when InheritRefs is false
	InheritRefs bool   // true when files, symbols, and tags were all omitted
	Branch      string // target repo's branch; "" for workspace or global
	Global      bool   // forces branch = ""
	Worktree    string // target repo's worktree; "" for workspace
	Author      string
	Source      string
	Pinned      bool
}

// RateInput is the input to Engine.Rate.
type RateInput struct {
	ID          string
	SessionID   string
	Verdict     Verdict
	Reason      string
	Replacement *RateReplacement
}

// RateResult is the outcome returned by Engine.Rate.
type RateResult struct {
	ID               string
	Action           RateAction
	ReplacementID    string
	ActiveDisputes   int
	DisputeThreshold int
	Pinned           bool
}

const defaultDisputeArchiveThreshold = 2

// DisputeArchiveThreshold reads RECARTO_DISPUTE_ARCHIVE_THRESHOLD; any
// non-positive or unparseable value falls back to 2.
func DisputeArchiveThreshold() int {
	raw := strings.TrimSpace(os.Getenv("RECARTO_DISPUTE_ARCHIVE_THRESHOLD"))
	if raw == "" {
		return defaultDisputeArchiveThreshold
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n <= 0 {
		return defaultDisputeArchiveThreshold
	}
	return n
}

func verdictRank(v Verdict) int {
	switch v {
	case VerdictVerified:
		return 4
	case VerdictIncorrect:
		return 3
	case VerdictOutdated:
		return 2
	case VerdictNoisy:
		return 1
	default:
		return 0
	}
}

func voteWins(candidate, current SessionVote) bool {
	if candidate.At != current.At {
		return candidate.At > current.At
	}
	cr, cur := verdictRank(candidate.Verdict), verdictRank(current.Verdict)
	if cr != cur {
		return cr > cur
	}
	return candidate.Reason > current.Reason
}

// mergeVotes performs a deterministic per-session LWW union over local and
// remote votes. It returns the merged map and whether the map changed relative
// to local.
func mergeVotes(local map[string]SessionVote, remote []SessionVote) (map[string]SessionVote, bool) {
	merged := make(map[string]SessionVote, len(local)+len(remote))
	for k, v := range local {
		merged[k] = v
	}
	changed := false
	for _, rv := range remote {
		if rv.SessionID == "" || !rv.Verdict.Valid() {
			continue
		}
		cur, exists := merged[rv.SessionID]
		if !exists {
			merged[rv.SessionID] = rv
			changed = true
			continue
		}
		if voteWins(rv, cur) {
			merged[rv.SessionID] = rv
			changed = true
		}
	}
	return merged, changed
}

type feedbackDerived struct {
	UpvoteCount        int
	NoiseCount         int
	DownvoteCount      int
	LastVerifiedAt     int64
	DisputedAt         int64
	DisputeReason      string
	ActiveDisputeCount int
}

func deriveFeedback(votes map[string]SessionVote) feedbackDerived {
	var d feedbackDerived
	for _, v := range votes {
		switch v.Verdict {
		case VerdictVerified:
			d.UpvoteCount++
			if v.At > d.LastVerifiedAt {
				d.LastVerifiedAt = v.At
			}
		case VerdictNoisy:
			d.NoiseCount++
		case VerdictOutdated, VerdictIncorrect:
			d.DownvoteCount++
		}
	}
	var best SessionVote
	haveBest := false
	for _, v := range votes {
		if !v.Verdict.IsDispute() || v.At <= d.LastVerifiedAt {
			continue
		}
		d.ActiveDisputeCount++
		if !haveBest || voteWins(v, best) || (v.At == best.At && verdictRank(v.Verdict) == verdictRank(best.Verdict) && v.Reason == best.Reason && v.SessionID > best.SessionID) {
			best = v
			haveBest = true
		}
	}
	if haveBest {
		d.DisputedAt = best.At
		d.DisputeReason = best.Reason
	}
	return d
}

// reconcileDisputeStatus computes the canonical (status, disputeArchived) after
// applying active dispute threshold rules. Pinned memories and terminal states
// (superseded, done, resolved, or non-dispute-archived) are never auto-archived.
func reconcileDisputeStatus(status string, pinned, disputeArchived bool, activeDisputes, threshold int) (string, bool) {
	if status == "" {
		status = "active"
	}
	if status == "superseded" || status == "done" || status == "resolved" {
		return status, false
	}
	if pinned {
		if status == "archived" && disputeArchived {
			return "active", false
		}
		return status, false
	}
	if status == "active" {
		if activeDisputes >= threshold {
			return "archived", true
		}
		return "active", false
	}
	if status == "archived" {
		if disputeArchived {
			if activeDisputes < threshold {
				return "active", false
			}
			return "archived", true
		}
		return "archived", false
	}
	return status, disputeArchived
}

func sortedVotes(votes map[string]SessionVote) []SessionVote {
	if len(votes) == 0 {
		return nil
	}
	out := make([]SessionVote, 0, len(votes))
	for _, v := range votes {
		out = append(out, v)
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].SessionID < out[j].SessionID
	})
	return out
}

func (e *Engine) loadVotes(ctx context.Context, recs []*Record) error {
	for _, r := range recs {
		m, err := loadVotesTx(ctx, e.st.DB, r.ID)
		if err != nil {
			return err
		}
		r.Votes = sortedVotes(m)
	}
	return nil
}

func loadVotesTx(ctx context.Context, c store.Conn, memoryID string) (map[string]SessionVote, error) {
	rows, err := c.QueryContext(ctx,
		`SELECT session_id, verdict, reason, at FROM memory_votes WHERE memory_id = ?`,
		memoryID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]SessionVote)
	for rows.Next() {
		var sv SessionVote
		var verdict string
		if err := rows.Scan(&sv.SessionID, &verdict, &sv.Reason, &sv.At); err != nil {
			return nil, err
		}
		sv.Verdict = Verdict(verdict)
		out[sv.SessionID] = sv
	}
	return out, rows.Err()
}

func writeVotesTx(ctx context.Context, c store.Conn, memoryID string, votes map[string]SessionVote) error {
	for _, v := range sortedVotes(votes) {
		if _, err := c.ExecContext(ctx,
			`INSERT INTO memory_votes(memory_id, session_id, verdict, reason, at)
			 VALUES (?,?,?,?,?)
			 ON CONFLICT(memory_id, session_id) DO UPDATE SET
			   verdict = excluded.verdict,
			   reason  = excluded.reason,
			   at      = excluded.at`,
			memoryID, v.SessionID, string(v.Verdict), v.Reason, v.At); err != nil {
			return err
		}
	}
	return nil
}

// Rate records or updates a session's verdict for a memory, optionally
// atomically replacing it when verdict is outdated or incorrect.
func (e *Engine) Rate(ctx context.Context, in RateInput) (RateResult, error) {
	if strings.TrimSpace(in.ID) == "" {
		return RateResult{}, errors.New("memory id is required")
	}
	if strings.TrimSpace(in.SessionID) == "" {
		return RateResult{}, errors.New("session id is required")
	}
	if !in.Verdict.Valid() {
		return RateResult{}, fmt.Errorf("invalid verdict %q: must be verified, noisy, outdated or incorrect", in.Verdict)
	}
	reason := strings.TrimSpace(in.Reason)
	if in.Verdict.IsDispute() && reason == "" {
		return RateResult{}, fmt.Errorf("reason is required for %s verdict", in.Verdict)
	}
	if in.Replacement != nil {
		if !in.Verdict.IsDispute() {
			return RateResult{}, fmt.Errorf("replacement is only valid with outdated or incorrect verdicts")
		}
		if strings.TrimSpace(in.Replacement.Body) == "" {
			return RateResult{}, errors.New("replacement body is required")
		}
		if in.Replacement.Kind != "" && !in.Replacement.Kind.Valid() {
			return RateResult{}, errInvalidKind
		}
	}

	threshold := DisputeArchiveThreshold()
	now := e.clk.Now().UnixMilli()
	var res RateResult

	if txErr := e.st.WriteTx(ctx, func(c store.Conn) error {
		var targetKind, searchText, branch, status, supersededBy string
		var pinned, disputeArchived int
		var targetUpdatedAt, archivedEpoch, lastUsedEpoch int64
		err := c.QueryRowContext(ctx,
			`SELECT kind, search_text, COALESCE(branch,''), status, COALESCE(superseded_by,''),
			        pinned, dispute_archived, updated_at, archived_epoch, last_used_epoch
			   FROM memories WHERE id = ?`, in.ID).Scan(
			&targetKind, &searchText, &branch, &status, &supersededBy,
			&pinned, &disputeArchived, &targetUpdatedAt, &archivedEpoch, &lastUsedEpoch)
		if errors.Is(err, sql.ErrNoRows) {
			res = RateResult{ID: in.ID, Action: RateActionNotFound}
			return nil
		}
		if err != nil {
			return err
		}

		localVotes, err := loadVotesTx(ctx, c, in.ID)
		if err != nil {
			return err
		}
		prev, hasPrev := localVotes[in.SessionID]
		if hasPrev && prev.Verdict == in.Verdict && prev.Reason == reason {
			if in.Replacement == nil {
				derived := deriveFeedback(localVotes)
				res = RateResult{
					ID:               in.ID,
					Action:           RateActionUnchanged,
					ActiveDisputes:   derived.ActiveDisputeCount,
					DisputeThreshold: threshold,
					Pinned:           pinned != 0,
				}
				return nil
			}
			if status == "superseded" {
				res = RateResult{
					ID:            in.ID,
					Action:        RateActionUnchanged,
					ReplacementID: supersededBy,
				}
				return nil
			}
		}

		at := now
		if hasPrev && prev.At >= at {
			at = prev.At + 1
		}

		if in.Replacement != nil {
			if status != "active" && status != "archived" {
				return fmt.Errorf("cannot replace memory %s with status %s", in.ID, status)
			}

			vote := SessionVote{SessionID: in.SessionID, Verdict: in.Verdict, Reason: reason, At: at}
			localVotes[in.SessionID] = vote
			if err := writeVotesTx(ctx, c, in.ID, map[string]SessionVote{in.SessionID: vote}); err != nil {
				return err
			}
			derived := deriveFeedback(localVotes)

			kind := in.Replacement.Kind
			if kind == "" {
				kind = Kind(targetKind)
			}
			repPinned := in.Replacement.Pinned || kind == KindDoNotRepeat
			refs := in.Replacement.Refs
			if in.Replacement.InheritRefs {
				refs, err = e.loadRefsTx(ctx, c, in.ID)
				if err != nil {
					return err
				}
			}
			repBranch := in.Replacement.Branch
			if in.Replacement.Global || branch == "" {
				repBranch = ""
			}
			nm := NewMemory{
				Kind:         kind,
				Title:        in.Replacement.Title,
				Body:         in.Replacement.Body,
				Refs:         refs,
				Branch:       repBranch,
				Worktree:     in.Replacement.Worktree,
				Author:       in.Replacement.Author,
				Source:       in.Replacement.Source,
				Pinned:       repPinned,
				SupersedesID: in.ID,
			}
			newID := ids.New()
			repSearchText := BuildSearchText(nm.Title, nm.Body, nm.Refs)
			set := shingleSet(nm.Body)
			bands := bandHashes(minHashSignature(set))
			sim := simHash64(set)
			supersededAt := max(now, targetUpdatedAt+1)
			if err := e.insert(ctx, c, newID, nm, repSearchText, sim, bands, now); err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx,
				`UPDATE memories
				    SET status = 'superseded',
				        superseded_by = ?,
				        dispute_archived = 0,
				        archived_epoch = 0,
				        updated_at = ?,
				        upvote_count = ?,
				        noise_count = ?,
				        downvote_count = ?,
				        last_verified_at = ?,
				        disputed_at = ?,
				        dispute_reason = ?,
				        active_dispute_count = ?
				  WHERE id = ?`,
				newID, supersededAt,
				derived.UpvoteCount, derived.NoiseCount, derived.DownvoteCount,
				derived.LastVerifiedAt, derived.DisputedAt, derived.DisputeReason,
				derived.ActiveDisputeCount, in.ID); err != nil {
				return err
			}
			if err := e.lex.Delete(ctx, c, in.ID); err != nil {
				return err
			}
			dirtyAt := max(supersededAt, at)
			if err := e.markDirty(ctx, c, newID, dirtyAt); err != nil {
				return err
			}
			if err := e.markDirty(ctx, c, in.ID, dirtyAt); err != nil {
				return err
			}
			res = RateResult{
				ID:            in.ID,
				Action:        RateActionSuperseded,
				ReplacementID: newID,
			}
			return nil
		}

		vote := SessionVote{SessionID: in.SessionID, Verdict: in.Verdict, Reason: reason, At: at}
		localVotes[in.SessionID] = vote
		if err := writeVotesTx(ctx, c, in.ID, map[string]SessionVote{in.SessionID: vote}); err != nil {
			return err
		}
		derived := deriveFeedback(localVotes)
		newStatus, newDisputeArchived := reconcileDisputeStatus(status, pinned != 0, disputeArchived != 0, derived.ActiveDisputeCount, threshold)

		epoch, err := getMetaInt(ctx, c, metaActivityEpoch, 1)
		if err != nil {
			return err
		}
		newLastUsed := lastUsedEpoch
		if in.Verdict == VerdictVerified {
			newLastUsed = epoch
		}
		newArchivedEpoch := archivedEpoch
		if status != "archived" && newStatus == "archived" {
			newArchivedEpoch = epoch
			if err := e.lex.Delete(ctx, c, in.ID); err != nil {
				return err
			}
		} else if status == "archived" && newStatus == "active" {
			newArchivedEpoch = 0
			if err := e.lex.Index(ctx, c, in.ID, searchText); err != nil {
				return err
			}
		}

		if _, err := c.ExecContext(ctx,
			`UPDATE memories
			    SET status = ?,
			        dispute_archived = ?,
			        archived_epoch = ?,
			        last_used_epoch = ?,
			        upvote_count = ?,
			        noise_count = ?,
			        downvote_count = ?,
			        last_verified_at = ?,
			        disputed_at = ?,
			        dispute_reason = ?,
			        active_dispute_count = ?
			  WHERE id = ?`,
			newStatus, boolToInt(newDisputeArchived), newArchivedEpoch, newLastUsed,
			derived.UpvoteCount, derived.NoiseCount, derived.DownvoteCount,
			derived.LastVerifiedAt, derived.DisputedAt, derived.DisputeReason,
			derived.ActiveDisputeCount, in.ID); err != nil {
			return err
		}

		dirtyAt := now
		if at > dirtyAt {
			dirtyAt = at
		}
		if err := e.markDirty(ctx, c, in.ID, dirtyAt); err != nil {
			return err
		}

		action := RateAction(in.Verdict)
		switch {
		case status != "archived" && newStatus == "archived":
			action = RateActionAutoArchived
		case status == "archived" && newStatus == "active":
			action = RateActionRestored
		case newStatus == "archived" && newDisputeArchived && in.Verdict.IsDispute():
			action = RateActionAutoArchived
		case in.Verdict.IsDispute():
			action = RateActionDisputed
		}

		res = RateResult{
			ID:               in.ID,
			Action:           action,
			ActiveDisputes:   derived.ActiveDisputeCount,
			DisputeThreshold: threshold,
			Pinned:           pinned != 0,
		}
		return nil
	}); txErr != nil {
		return RateResult{}, txErr
	}

	if res.Action == RateActionSuperseded {
		_ = e.led.Incr(ctx, "lifetime", "memories_recorded", 1)
	}
	return res, nil
}

// ListDisputed returns active memories that currently have at least one active
// dispute (including disputed pinned memories), ordered newest dispute first.
func (e *Engine) ListDisputed(ctx context.Context, branch string) ([]*Record, error) {
	q := selectMemoriesSQL + ` WHERE status = 'active' AND active_dispute_count > 0`
	var args []any
	if branch != "" {
		q += ` AND (branch IS NULL OR branch = ?)`
		args = append(args, branch)
	}
	q += ` ORDER BY disputed_at DESC, id`
	rows, err := e.st.DB.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	recs, err := scanMemories(rows)
	rows.Close()
	if err != nil {
		return nil, err
	}
	if err := e.loadRefs(ctx, recs); err != nil {
		return nil, err
	}
	if err := e.loadVotes(ctx, recs); err != nil {
		return nil, err
	}
	return recs, nil
}
