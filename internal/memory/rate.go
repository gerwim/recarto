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
	Worktree    string // target repo's worktree; "" for workspace
	Replacement *RateReplacement
	AllowSecret bool // CLI-only override; never persisted or exposed on MCP tools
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

type rateTarget struct {
	kind            string
	searchText      string
	branch          string
	status          string
	supersededBy    string
	pinned          bool
	disputeArchived bool
	updatedAt       int64
	archivedEpoch   int64
	lastUsedEpoch   int64
}

func validateRateInput(in RateInput) (string, error) {
	if strings.TrimSpace(in.ID) == "" {
		return "", errors.New("memory id is required")
	}
	if strings.TrimSpace(in.SessionID) == "" {
		return "", errors.New("session id is required")
	}
	if !in.Verdict.Valid() {
		return "", fmt.Errorf("invalid verdict %q: must be verified, noisy, outdated or incorrect", in.Verdict)
	}
	reason := strings.TrimSpace(in.Reason)
	if in.Verdict.IsDispute() && reason == "" {
		return "", fmt.Errorf("reason is required for %s verdict", in.Verdict)
	}
	if in.Replacement != nil {
		if !in.Verdict.IsDispute() {
			return "", fmt.Errorf("replacement is only valid with outdated or incorrect verdicts")
		}
		if strings.TrimSpace(in.Replacement.Body) == "" {
			return "", errors.New("replacement body is required")
		}
		if in.Replacement.Kind != "" && !in.Replacement.Kind.Valid() {
			return "", errInvalidKind
		}
	}
	return reason, nil
}

func loadRateTargetTx(ctx context.Context, c store.Conn, id string) (rateTarget, bool, error) {
	var t rateTarget
	var pinned, disputeArchived int
	err := c.QueryRowContext(ctx,
		`SELECT kind, search_text, COALESCE(branch,''), status, COALESCE(superseded_by,''),
		        pinned, dispute_archived, updated_at, archived_epoch, last_used_epoch
		   FROM memories WHERE id = ?`, id).Scan(
		&t.kind, &t.searchText, &t.branch, &t.status, &t.supersededBy,
		&pinned, &disputeArchived, &t.updatedAt, &t.archivedEpoch, &t.lastUsedEpoch)
	if errors.Is(err, sql.ErrNoRows) {
		return rateTarget{}, false, nil
	}
	if err != nil {
		return rateTarget{}, false, err
	}
	t.pinned = pinned != 0
	t.disputeArchived = disputeArchived != 0
	return t, true, nil
}

func rateIdempotentResult(in RateInput, target rateTarget, localVotes map[string]SessionVote, reason string, threshold int) (RateResult, bool) {
	prev, hasPrev := localVotes[in.SessionID]
	if !hasPrev || prev.Verdict != in.Verdict || prev.Reason != reason {
		return RateResult{}, false
	}
	if in.Replacement == nil {
		derived := deriveFeedback(localVotes)
		return RateResult{
			ID:               in.ID,
			Action:           RateActionUnchanged,
			ActiveDisputes:   derived.ActiveDisputeCount,
			DisputeThreshold: threshold,
			Pinned:           target.pinned,
		}, true
	}
	if target.status == "superseded" {
		return RateResult{
			ID:            in.ID,
			Action:        RateActionUnchanged,
			ReplacementID: target.supersededBy,
		}, true
	}
	return RateResult{}, false
}

func (e *Engine) rateWithReplacementTx(ctx context.Context, c store.Conn, in RateInput, target rateTarget, localVotes map[string]SessionVote, reason string, at, now int64) (RateResult, error) {
	if target.status != "active" && target.status != "archived" {
		return RateResult{}, fmt.Errorf("cannot replace memory %s with status %s", in.ID, target.status)
	}
	vote := SessionVote{SessionID: in.SessionID, Verdict: in.Verdict, Reason: reason, At: at}
	localVotes[in.SessionID] = vote
	if err := writeVotesTx(ctx, c, in.ID, map[string]SessionVote{in.SessionID: vote}); err != nil {
		return RateResult{}, err
	}
	derived := deriveFeedback(localVotes)

	kind := in.Replacement.Kind
	if kind == "" {
		kind = Kind(target.kind)
	}
	repPinned := in.Replacement.Pinned || kind == KindDoNotRepeat
	refs := in.Replacement.Refs
	if in.Replacement.InheritRefs {
		var err error
		refs, err = e.loadRefsTx(ctx, c, in.ID)
		if err != nil {
			return RateResult{}, err
		}
		for i := range refs {
			refs[i].AnchorHash = ""
		}
	}
	refs, err := e.snapshotRefs(ctx, in.Replacement.Worktree, refs)
	if err != nil {
		return RateResult{}, err
	}
	repBranch := in.Replacement.Branch
	if in.Replacement.Global || target.branch == "" {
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
	supersededAt := max(now, target.updatedAt+1)
	if err := e.insert(ctx, c, newID, nm, repSearchText, sim, bands, now, []string{in.ID}); err != nil {
		return RateResult{}, err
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
		return RateResult{}, err
	}
	if err := e.lex.Delete(ctx, c, in.ID); err != nil {
		return RateResult{}, err
	}
	dirtyAt := max(supersededAt, at)
	if err := e.markDirty(ctx, c, newID, dirtyAt); err != nil {
		return RateResult{}, err
	}
	if err := e.markDirty(ctx, c, in.ID, dirtyAt); err != nil {
		return RateResult{}, err
	}
	return RateResult{ID: in.ID, Action: RateActionSuperseded, ReplacementID: newID}, nil
}

func (e *Engine) rateVoteOnlyTx(ctx context.Context, c store.Conn, in RateInput, target rateTarget, localVotes map[string]SessionVote, reason string, at, now int64, threshold int) (RateResult, error) {
	vote := SessionVote{SessionID: in.SessionID, Verdict: in.Verdict, Reason: reason, At: at}
	localVotes[in.SessionID] = vote
	if err := writeVotesTx(ctx, c, in.ID, map[string]SessionVote{in.SessionID: vote}); err != nil {
		return RateResult{}, err
	}
	derived := deriveFeedback(localVotes)
	newStatus, newDisputeArchived := reconcileDisputeStatus(target.status, target.pinned, target.disputeArchived, derived.ActiveDisputeCount, threshold)

	epoch, err := getMetaInt(ctx, c, metaActivityEpoch, 1)
	if err != nil {
		return RateResult{}, err
	}
	newLastUsed := target.lastUsedEpoch
	if in.Verdict == VerdictVerified {
		newLastUsed = epoch
	}
	newArchivedEpoch := target.archivedEpoch
	if target.status != "archived" && newStatus == "archived" {
		newArchivedEpoch = epoch
		if err := e.lex.Delete(ctx, c, in.ID); err != nil {
			return RateResult{}, err
		}
	} else if target.status == "archived" && newStatus == "active" {
		newArchivedEpoch = 0
		if err := e.lex.Index(ctx, c, in.ID, target.searchText); err != nil {
			return RateResult{}, err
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
		return RateResult{}, err
	}

	if err := e.markDirty(ctx, c, in.ID, max(now, at)); err != nil {
		return RateResult{}, err
	}

	action := RateAction(in.Verdict)
	switch {
	case target.status != "archived" && newStatus == "archived":
		action = RateActionAutoArchived
	case target.status == "archived" && newStatus == "active":
		action = RateActionRestored
	case newStatus == "archived" && newDisputeArchived && in.Verdict.IsDispute():
		action = RateActionAutoArchived
	case in.Verdict.IsDispute():
		action = RateActionDisputed
	}

	return RateResult{
		ID:               in.ID,
		Action:           action,
		ActiveDisputes:   derived.ActiveDisputeCount,
		DisputeThreshold: threshold,
		Pinned:           target.pinned,
	}, nil
}

// Rate records or updates a session's verdict for a memory, optionally
// atomically replacing it when verdict is outdated or incorrect.
func (e *Engine) Rate(ctx context.Context, in RateInput) (RateResult, error) {
	reason, err := validateRateInput(in)
	if err != nil {
		return RateResult{}, err
	}
	if err := CheckRateSecrets(in); err != nil {
		return RateResult{}, err
	}

	threshold := DisputeArchiveThreshold()
	now := e.clk.Now().UnixMilli()
	var res RateResult

	if txErr := e.st.WriteTx(ctx, func(c store.Conn) error {
		target, found, err := loadRateTargetTx(ctx, c, in.ID)
		if err != nil {
			return err
		}
		if !found {
			res = RateResult{ID: in.ID, Action: RateActionNotFound}
			return nil
		}

		localVotes, err := loadVotesTx(ctx, c, in.ID)
		if err != nil {
			return err
		}

		var updatedRefs []Ref
		hashesChanged := false
		if in.Verdict == VerdictVerified && in.Replacement == nil {
			curRefs, err := e.loadRefsTx(ctx, c, in.ID)
			if err != nil {
				return err
			}
			snapRefs, err := e.snapshotRefs(ctx, in.Worktree, curRefs)
			if err != nil {
				return err
			}
			for i := range snapRefs {
				if snapRefs[i].AnchorHash != "" && snapRefs[i].AnchorHash != curRefs[i].AnchorHash {
					updatedRefs = append(updatedRefs, snapRefs[i])
					hashesChanged = true
				}
			}
		}

		if !hashesChanged {
			if idem, ok := rateIdempotentResult(in, target, localVotes, reason, threshold); ok {
				res = idem
				return nil
			}
		}

		at := now
		if prev, hasPrev := localVotes[in.SessionID]; hasPrev && prev.At >= at {
			at = prev.At + 1
		}
		if in.Replacement != nil {
			res, err = e.rateWithReplacementTx(ctx, c, in, target, localVotes, reason, at, now)
			return err
		}
		for _, r := range updatedRefs {
			if _, err := c.ExecContext(ctx,
				`UPDATE memory_refs SET anchor_hash = ?
				  WHERE memory_id = ? AND ref_type = ? AND ref_value = ?`,
				r.AnchorHash, in.ID, string(r.Type), r.Value); err != nil {
				return err
			}
		}
		res, err = e.rateVoteOnlyTx(ctx, c, in, target, localVotes, reason, at, now, threshold)
		return err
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
