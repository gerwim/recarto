package memory

import (
	"context"
	"fmt"
	"strings"
)

// ResolvedRef is the worktree code-graph state for one file or symbol ref.
type ResolvedRef struct {
	Ref     Ref
	Present bool     // true when the file or symbol exists in the worktree graph
	Hash    string   // current normalized hash ("" when absent or unhashed)
	Files   []string // for RefSymbol: sorted distinct repo-relative file paths of matched node(s)
}

// DriftedMemory pairs an active memory with its drifted code refs.
type DriftedMemory struct {
	Record      *Record
	DriftedRefs []Ref
}

// RefResolver reports which of a memory's code refs point at code NOT present in
// a worktree, and resolves current normalized hashes for drift detection. The
// graph-backed implementation lives in internal/app and queries the code graph
// (files/nodes) in the shared store; tests inject a fake. A nil resolver, or
// one whose worktree has no graph rows, disables the check so recall behaves
// cleanly (graceful degradation).
type RefResolver interface {
	// Dangling returns the subset of refs whose referenced code is absent from
	// worktree. Implementations MUST return nil (nothing dangles) when worktree
	// has no graph rows. tag refs are not code and are never returned.
	Dangling(ctx context.Context, worktree string, refs []Ref) ([]Ref, error)

	// ResolveRefs resolves each file and symbol ref against worktree's code graph.
	// Returns (nil, false, nil) when worktree has no indexed graph rows.
	ResolveRefs(ctx context.Context, worktree string, refs []Ref) (resolved []ResolvedRef, indexed bool, err error)
}

// SetRefResolver installs the resolvability backend (called once during wiring).
func (e *Engine) SetRefResolver(r RefResolver) { e.res = r }

// Dangling returns r's code refs that are absent from worktree: nil when no
// resolver is set, worktree is "" or r has no file/symbol refs.
func (e *Engine) Dangling(ctx context.Context, worktree string, r *Record) ([]Ref, error) {
	code := codeRefsOf(r.Refs)
	if e.res == nil || worktree == "" || len(code) == 0 {
		return nil, nil
	}
	return e.res.Dangling(ctx, worktree, code)
}

// EvaluateRefs resolves r's code refs against worktree and returns (dangling, drifted).
// Returns (nil, nil, nil) when no resolver is set, worktree is "", r has no code refs,
// or worktree has no indexed graph rows.
func (e *Engine) EvaluateRefs(ctx context.Context, worktree string, r *Record) ([]Ref, []Ref, error) {
	if r == nil || e.res == nil || worktree == "" {
		return nil, nil, nil
	}
	code := codeRefsOf(r.Refs)
	if len(code) == 0 {
		return nil, nil, nil
	}
	resolved, indexed, err := e.res.ResolveRefs(ctx, worktree, code)
	if err != nil || !indexed {
		return nil, nil, err
	}
	dangling, drifted := evaluateRefs(resolved)
	return dangling, drifted, nil
}

func evaluateRefs(resolved []ResolvedRef) (dangling, drifted []Ref) {
	// False-positive prevention: when a memory anchors both a symbol S in file F
	// and file F itself, ignore F's file-level hash so unrelated edits in F do
	// not trigger drift.
	coveredFiles := make(map[string]bool)
	for _, rr := range resolved {
		if rr.Ref.Type == RefSymbol && rr.Present {
			for _, f := range rr.Files {
				coveredFiles[f] = true
			}
		}
	}
	for _, rr := range resolved {
		if !rr.Present {
			dangling = append(dangling, rr.Ref)
			continue
		}
		if rr.Ref.Type == RefFile && coveredFiles[rr.Ref.Value] {
			continue
		}
		if rr.Ref.AnchorHash == "" || rr.Hash == "" {
			continue
		}
		if rr.Ref.AnchorHash != rr.Hash {
			drifted = append(drifted, rr.Ref)
		}
	}
	return dangling, drifted
}

// snapshotRefs returns a copy of refs with AnchorHash populated from worktree's
// current code graph for any present file/symbol ref.
func (e *Engine) snapshotRefs(ctx context.Context, worktree string, refs []Ref) ([]Ref, error) {
	out := make([]Ref, len(refs))
	copy(out, refs)
	if e.res == nil || worktree == "" || len(codeRefsOf(out)) == 0 {
		return out, nil
	}
	resolved, indexed, err := e.res.ResolveRefs(ctx, worktree, out)
	if err != nil || !indexed {
		return out, err
	}
	type refKey struct {
		t RefType
		v string
	}
	hashes := make(map[refKey]string, len(resolved))
	for _, rr := range resolved {
		if rr.Present && rr.Hash != "" {
			hashes[refKey{rr.Ref.Type, rr.Ref.Value}] = rr.Hash
		}
	}
	for i := range out {
		if out[i].Type != RefFile && out[i].Type != RefSymbol {
			continue
		}
		if h, ok := hashes[refKey{out[i].Type, out[i].Value}]; ok {
			out[i].AnchorHash = h
		} else {
			out[i].AnchorHash = ""
		}
	}
	return out, nil
}

// ListDrifted returns active memories in branch (or all branches when branch == "")
// that have at least one drifted code ref in worktree.
func (e *Engine) ListDrifted(ctx context.Context, worktree, branch string) ([]DriftedMemory, error) {
	if e.res == nil || worktree == "" {
		return nil, nil
	}
	q := selectMemoriesSQL + ` WHERE status = 'active'
		AND EXISTS (SELECT 1 FROM memory_refs r WHERE r.memory_id = memories.id AND r.anchor_hash <> '')`
	var args []any
	if branch != "" {
		q += ` AND (branch IS NULL OR branch = ?)`
		args = append(args, branch)
	}
	q += ` ORDER BY updated_at DESC, id ASC`
	recs, err := e.readRecords(ctx, true, q, args...)
	if err != nil {
		return nil, err
	}
	var out []DriftedMemory
	for _, r := range recs {
		_, drifted, err := e.EvaluateRefs(ctx, worktree, r)
		if err != nil {
			return nil, err
		}
		if len(drifted) > 0 {
			out = append(out, DriftedMemory{Record: r, DriftedRefs: drifted})
		}
	}
	return out, nil
}

// codeRefsOf returns only file/symbol refs (tags are not code).
func codeRefsOf(refs []Ref) []Ref {
	var out []Ref
	for _, r := range refs {
		if r.Type == RefFile || r.Type == RefSymbol {
			out = append(out, r)
		}
	}
	return out
}

// DisputeCaveat renders the active-dispute warning for r, or "" when r has no
// active disputes.
func DisputeCaveat(r *Record) string {
	if r == nil || r.ActiveDisputeCount <= 0 {
		return ""
	}
	reason := strings.TrimSpace(r.DisputeReason)
	if r.Pinned {
		if reason == "" {
			return fmt.Sprintf("⚠ pinned memory disputed (%d sessions)", r.ActiveDisputeCount)
		}
		return fmt.Sprintf("⚠ pinned memory disputed (%d sessions): %s", r.ActiveDisputeCount, reason)
	}
	threshold := DisputeArchiveThreshold()
	if reason == "" {
		return fmt.Sprintf("⚠ disputed (%d/%d)", r.ActiveDisputeCount, threshold)
	}
	return fmt.Sprintf("⚠ disputed (%d/%d): %s", r.ActiveDisputeCount, threshold, reason)
}

func driftCaveat(drifted []Ref, canRate bool) string {
	if len(drifted) == 0 {
		return ""
	}
	vals := make([]string, 0, len(drifted))
	for _, d := range drifted {
		vals = append(vals, d.Value)
	}
	warning := fmt.Sprintf("⚠ anchored code changed since last verified: %s — verify", strings.Join(vals, ", "))
	if canRate {
		warning += " and call rate_memory"
	}
	return warning
}

// Caveat renders the highest-priority warning for a recalled memory, or "" when
// none applies: dangling code refs > active disputes > anchor drift.
func (r RecallResult) Caveat() string {
	return r.CaveatWithRating(true)
}

// CaveatWithRating only suggests rate_memory to clients offering the tool.
// Keep the full warning and any user-supplied dispute reason in either case.
func (r RecallResult) CaveatWithRating(canRate bool) string {
	if len(r.DanglingRefs) > 0 {
		vals := make([]string, 0, len(r.DanglingRefs))
		for _, d := range r.DanglingRefs {
			vals = append(vals, d.Value)
		}
		branch := "unknown"
		if r.Record != nil && r.Record.Branch != "" {
			branch = r.Record.Branch
		}
		return fmt.Sprintf("⚠ references code not present in this worktree (branch %s): %s — may not apply to the current branch",
			branch, strings.Join(vals, ", "))
	}
	if dc := DisputeCaveat(r.Record); dc != "" {
		return dc
	}
	return driftCaveat(r.DriftedRefs, canRate)
}
