package memory

import (
	"context"
	"database/sql"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/terms"
)

// Recall scoring weights. Structural overlap is strongest; lexical and semantic
// ranking share the relevance weight when both retrieval arms run.
const (
	wStructural = 0.55
	wRelevance  = 0.45
	// Priors are 1/100 of their former weights, preserving their 3:2:1 ratio
	// and baseline order. At the old weights they swamped RRF relevance (MRR
	// 0.88 → 0.60) and lifted repo-global memories onto unrelated queries.
	wRecency       = 0.0015
	wReinforcement = 0.0010
	wBranch        = 0.0005
	rrfK           = 60

	recencyHalfLifeMs   = float64(14 * 24 * 60 * 60 * 1000) // 14 days
	DefaultRecallBudget = 1500
	defaultLimit        = 50

	// pinSubBudgetDivisor bounds the "dedicated sub-budget" for pinned do_not_repeat
	// (spec §9.2): pins may consume at most budget/pinSubBudgetDivisor tokens, so a
	// pin-heavy branch cannot drown the query. The single top-ranked pin is always
	// included regardless (the §9.2 floor).
	pinSubBudgetDivisor = 2

	// danglingDemotion multiplies the score of a non-pinned, non-bug memory whose
	// every code ref is absent from the current worktree (spec §5.3).
	danglingDemotion = 0.25

	// driftDemotion multiplies the score of a memory whose anchored code changed
	// since it was last verified.
	driftDemotion = 0.85
)

// RecallQuery is the input to Engine.Recall.
type RecallQuery struct {
	TaskHint       string
	Files          []string
	Symbols        []string
	Kind           Kind    // "" → any kind
	Branch         string  // current branch, for branch-affinity boost
	Baseline       bool    // session-start: also seed candidates with recent cerebrum memories (no query needed)
	Limit          int     // max returned query-matched results (0 → default)
	TokenBudget    int     // 0 → default
	Worktree       string  // current worktree absolute path, for ref-resolvability
	MinScore       float64 // drop candidates scoring below this (0 → no floor)
	LexicalOnly    bool    // skip semantic retrieval on hot code-pattern hooks
	NoRefExpansion bool    // use files and symbols as structural anchors only
	// AcceptRefs optionally restricts records before scoring and limiting,
	// for callers that know which files and symbols belong together.
	AcceptRefs func([]Ref) bool
}

// RecallResult is a selected memory with its score and per-signal breakdown.
type RecallResult struct {
	Record       *Record
	Score        float64
	Signals      map[string]float64
	DanglingRefs []Ref // code refs absent from the current worktree (nil if none)
	DriftedRefs  []Ref // code refs whose normalized hash changed since last verified (nil if none)
}

// Keep the explanation's per-signal weights in sync with scoreRecord.
func textWeight(hasSemantic bool) float64 {
	if hasSemantic {
		return wRelevance / 2
	}
	return wRelevance
}

// MatchedOn names the signals that drove this result's score, ordered by weighted
// contribution (desc), keeping any whose contribution is at least 20% of the top
// signal's. It lets a consuming LLM see *why* a memory surfaced. Returns nil when
// nothing contributed.
func (r RecallResult) MatchedOn() []string {
	_, hasSemantic := r.Signals["semantic"]
	relevance := textWeight(hasSemantic)
	weights := map[string]float64{
		"structural": wStructural, "lexical": relevance, "semantic": relevance, "recency": wRecency,
		"reinforcement": wReinforcement, "branch": wBranch,
	}
	type contrib struct {
		name string
		v    float64
	}
	var cs []contrib
	var top float64
	for name, w := range weights {
		v := w * r.Signals[name]
		if v > top {
			top = v
		}
		cs = append(cs, contrib{name, v})
	}
	if top <= 0 {
		return nil
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].v != cs[j].v {
			return cs[i].v > cs[j].v
		}
		return cs[i].name < cs[j].name
	})
	var out []string
	for _, c := range cs {
		if c.v >= 0.2*top {
			out = append(out, c.name)
		}
	}
	return out
}

// RecallResultSet wraps the selected results with budget telemetry so a caller
// can tell whether ranked candidates were dropped for space (Truncated) and how
// much of the budget the returned set consumed (TokensUsed).
type RecallResultSet struct {
	Results    []RecallResult
	TokensUsed int
	Truncated  bool
}

// Recall combines FTS5 BM25 and semantic ranks with structural references,
// applying a calibrated relevance floor before adding pins and baseline seeds.
func (e *Engine) Recall(ctx context.Context, q RecallQuery) (RecallResultSet, error) {
	scored, limit, err := e.scored(ctx, q)
	if err != nil {
		return RecallResultSet{}, err
	}
	budget := q.TokenBudget
	if budget <= 0 {
		budget = DefaultRecallBudget
	}
	out, used, truncated := selectWithinBudget(scored, budget, limit)
	if len(out) == 0 {
		// A recall that surfaces nothing above threshold — whether no candidates
		// matched or the budget excluded them all — is a miss. This counter is the
		// evidence that justifies (or not) the deferred embeddings path (§9.2/§10).
		_ = e.led.Incr(ctx, "lifetime", "recall_misses", 1)
		return RecallResultSet{}, nil
	}
	_ = e.stampRecalled(ctx, out, !q.Baseline)
	return RecallResultSet{Results: out, TokensUsed: used, Truncated: truncated}, nil
}

// Ranked returns q's candidates in recall order — pinned do_not_repeat by
// score, then the rest by score, at most q.Limit of them (0 → default) — with
// Recall's scores and dangling refs, but without its token-budget selection,
// its usage stamps or its counters.
func (e *Engine) Ranked(ctx context.Context, q RecallQuery) ([]RecallResult, error) {
	scored, limit, err := e.scored(ctx, q)
	if err != nil {
		return nil, err
	}
	out, _, _ := selectWithinBudget(scored, math.MaxInt, limit)
	return out, nil
}

// NoteQueryResults accounts for an explicit lookup after its final budget and
// cross-store selection. Only memories actually returned refresh their age.
func (e *Engine) NoteQueryResults(ctx context.Context, rs []RecallResult) {
	if len(rs) == 0 {
		_ = e.led.Incr(ctx, "lifetime", "recall_misses", 1)
		return
	}
	_ = e.stampRecalled(ctx, rs, true)
}

// NoteRecalled counts rs as recalled and stamps recall_count without refreshing
// last_used_epoch (used by passive SessionStart / baseline callers).
func (e *Engine) NoteRecalled(ctx context.Context, rs []RecallResult) {
	_ = e.stampRecalled(ctx, rs, false)
}

// Record usage and accounting for one delivered page together. Passive
// suggestions and repeatedly noisy memories do not refresh their age.
func (e *Engine) stampRecalled(ctx context.Context, rs []RecallResult, refreshEpoch bool) error {
	if len(rs) == 0 {
		return nil
	}
	used := 0
	ids := make([]string, len(rs))
	for i, r := range rs {
		used += r.Record.estimatedTokens()
		ids[i] = r.Record.ID
	}
	return e.st.WriteTx(ctx, func(c store.Conn) error {
		epoch, err := getMetaInt(ctx, c, metaActivityEpoch, 1)
		if err != nil {
			return err
		}
		if err := execIn(ctx, c, `UPDATE memories
     SET last_used_epoch=CASE WHEN ?=1 AND NOT (noise_count>=2 AND upvote_count=0)
                             THEN ? ELSE last_used_epoch END,
         recall_count=recall_count+1
     WHERE id IN (%s)`, ids, refreshEpoch, epoch); err != nil {
			return err
		}
		if err := ledger.IncrIn(ctx, c, "lifetime", "memories_recalled", int64(len(rs))); err != nil {
			return err
		}
		return ledger.IncrIn(ctx, c, "lifetime", "recall_tokens_injected", int64(used))
	})
}

type textRank struct{ lexical, semantic float64 }

type textMatches struct {
	ranks       map[string]textRank
	hasSemantic bool
	related     bool
}

func reciprocalRank(position int) float64 {
	return float64(rrfK+1) / float64(rrfK+1+position)
}

// Filter text evidence before adding independent anchors and pins. A
// memory admitted by those signals must not regain a rejected text rank.
func (e *Engine) rankText(ctx context.Context, q RecallQuery, n int) (textMatches, error) {
	q.TaskHint = terms.Focus(q.TaskHint)
	text := lexicalQueryText(q)
	lex, err := e.lex.Search(ctx, text, q.Kind, n)
	if err != nil {
		return textMatches{}, err
	}
	sem := e.semanticArm(ctx, q, n, lex)
	ranks := make(map[string]textRank, len(lex))
	for rank, hit := range lex {
		ranks[hit.ID] = textRank{lexical: reciprocalRank(rank)}
	}
	if sem != nil {
		for rank, id := range sem.ranked {
			score := ranks[id]
			score.semantic = reciprocalRank(rank)
			ranks[id] = score
		}
	}
	matches := textMatches{ranks: ranks, hasSemantic: sem != nil, related: true}
	e.refineText(ctx, q, text, lex, sem, &matches)
	return matches, nil
}

// scored returns q's scored candidates, unsorted, and the cap on returned
// results that are not pins.
func (e *Engine) scored(ctx context.Context, q RecallQuery) ([]RecallResult, int, error) {
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	// `limit` caps the *returned* set (applied in selectWithinBudget). The
	// candidate pool stays at least defaultLimit wide so ranking quality does not
	// degrade when the caller asks for only a few results.
	candidateN := max(limit, defaultLimit)

	text, err := e.rankText(ctx, q, candidateN)
	if err != nil {
		return nil, 0, err
	}
	idset := make(map[string]bool, len(text.ranks))
	for id := range text.ranks {
		idset[id] = true
	}
	refs := requestedRefs(q)
	matched, err := e.addRefMatches(ctx, refs, q.Kind, idset)
	if err != nil {
		return nil, 0, err
	}
	related := text.related || matched
	if related && (q.Kind == "" || q.Kind == KindDoNotRepeat) {
		pinned, err := e.pinnedIDs(ctx, q.Branch)
		if err != nil {
			return nil, 0, err
		}
		for _, id := range pinned {
			idset[id] = true
		}
	}

	if q.Baseline && related {
		base, err := e.baselineIDs(ctx, q.Branch, q.Kind, candidateN)
		if err != nil {
			return nil, 0, err
		}
		for _, id := range base {
			idset[id] = true
		}
	}

	recs, err := e.loadByIDs(ctx, idset)
	if err != nil {
		return nil, 0, err
	}

	now := e.clk.Now().UnixMilli()
	scored := make([]RecallResult, 0, len(recs))
	for _, r := range recs {
		if r.Status != "active" {
			continue
		}
		// An explicit kind filter is authoritative: pinned do_not_repeat are
		// filtered like any other kind. §9.2's always-include guarantee applies to
		// UNFILTERED recall (q.Kind == ""); pins additionally retain their
		// session-start tier and just-in-time anchored surfacing, so they are not
		// lost when a caller deliberately narrows by kind.
		if q.Kind != "" && r.Kind != q.Kind {
			continue
		}
		if q.AcceptRefs != nil && !q.AcceptRefs(r.Refs) {
			continue
		}
		sr, err := e.scoreRecord(ctx, q, r, now, text.ranks[r.ID], refs.overlap(r.Refs), text.hasSemantic)
		if err != nil {
			return nil, 0, err
		}
		scored = append(scored, sr)
	}

	if q.MinScore > 0 {
		kept := scored[:0]
		for _, s := range scored {
			if s.Score >= q.MinScore {
				kept = append(kept, s)
			}
		}
		scored = kept
	}

	return scored, limit, nil
}

// scoreRecord scores one candidate from its arms' ranks and structural score,
// demoting it when every code ref it holds is missing from q's worktree or when
// any anchored code ref has drifted.
func (e *Engine) scoreRecord(ctx context.Context, q RecallQuery, r *Record, now int64,
	text textRank, structural float64, hasSem bool) (RecallResult, error) {
	sig := map[string]float64{
		"lexical":       text.lexical,
		"structural":    structural,
		"recency":       math.Exp(-float64(now-r.UpdatedAt) / recencyHalfLifeMs),
		"reinforcement": math.Min(1, math.Log1p(float64(r.ReinforcementCount))/math.Log(11)),
		"branch":        0,
	}
	if hasSem {
		sig["semantic"] = text.semantic
	}
	if r.Branch == "" || r.Branch == q.Branch {
		sig["branch"] = 1
	}
	score := (wStructural*sig["structural"] + textWeight(hasSem)*(text.lexical+text.semantic) +
		wRecency*sig["recency"] + wReinforcement*sig["reinforcement"] +
		wBranch*sig["branch"]) * r.Confidence * trustFactor(r)

	dangling, drifted, err := e.EvaluateRefs(ctx, q.Worktree, r)
	if err != nil {
		return RecallResult{}, err
	}
	if len(dangling) > 0 {
		privileged := r.Pinned || r.Kind == KindBug
		if len(dangling) == len(codeRefsOf(r.Refs)) && !privileged {
			score *= danglingDemotion
		}
	}
	if len(drifted) > 0 {
		score *= driftDemotion
	}
	return RecallResult{Record: r, Score: score, Signals: sig, DanglingRefs: dangling, DriftedRefs: drifted}, nil
}

func trustFactor(r *Record) float64 {
	if r == nil {
		return 1.0
	}
	f := 1.0
	if r.UpvoteCount > 0 {
		f *= 1.0 + 0.20*math.Min(1.0, math.Log1p(float64(r.UpvoteCount))/math.Log(11))
	}
	if r.NoiseCount > 0 {
		denom := max(3, max(r.RecallCount, r.NoiseCount+r.UpvoteCount))
		f *= 1.0 - 0.15*math.Min(1.0, float64(r.NoiseCount)/float64(denom))
	}
	if !r.Pinned && r.UpvoteCount == 0 && r.RecallCount >= 15 &&
		(r.Kind == KindLearning || r.Kind == KindDecision) {
		f *= 0.92
	}
	if r.ActiveDisputeCount > 0 {
		f *= 0.35
	}
	return f
}

// selectWithinBudget assembles the returned set: pinned do_not_repeat first under
// a dedicated sub-budget (spec §9.2 — the top-ranked pin is always kept; lower-
// ranked pins are dropped once the sub-budget is spent so a pin-heavy branch
// cannot drown the query), then the highest-ranked remaining records up to the
// token budget and the caller's `limit` (max returned query-matched results). It
// returns the selection and its estimated token cost. It is a pure function (no
// side effects) so the caller owns the ledger accounting and the miss decision.
func selectWithinBudget(scored []RecallResult, budget, limit int) (out []RecallResult, used int, truncated bool) {
	var pinned, rest []RecallResult
	for _, s := range scored {
		if s.Record.Kind == KindDoNotRepeat && s.Record.Pinned {
			pinned = append(pinned, s)
		} else {
			rest = append(rest, s)
		}
	}
	byScore := func(a, b RecallResult) bool {
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		return a.Record.ID < b.Record.ID
	}
	sort.Slice(pinned, func(i, j int) bool { return byScore(pinned[i], pinned[j]) })
	sort.Slice(rest, func(i, j int) bool { return byScore(rest[i], rest[j]) })

	// Pins: the top-ranked pin is always included (the §9.2 floor); add further
	// pins by score only while the dedicated sub-budget allows.
	pinBudget := budget / pinSubBudgetDivisor
	for i, s := range pinned {
		t := s.Record.estimatedTokens()
		if i > 0 && used+t > pinBudget {
			truncated = true
			continue
		}
		out = append(out, s)
		used += t
	}

	// Rest: highest-ranked first, bounded by the token budget and `limit`.
	restCount := 0
	for _, s := range rest {
		if limit > 0 && restCount >= limit {
			truncated = true
			break
		}
		t := s.Record.estimatedTokens()
		if used+t > budget {
			truncated = true
			continue
		}
		out = append(out, s)
		used += t
		restCount++
	}
	return out, used, truncated
}

// lexicalQueryText assembles the BM25 query from the task hint, file basenames,
// and symbol names.
func lexicalQueryText(q RecallQuery) string {
	if q.NoRefExpansion {
		return q.TaskHint
	}
	parts := []string{q.TaskHint}
	for _, f := range q.Files {
		parts = append(parts, filepath.Base(f))
	}
	parts = append(parts, q.Symbols...)
	return strings.Join(parts, " ")
}

// A file and a symbol with the same spelling are distinct anchors.
// Repeating either in the request must not inflate the overlap.
type queryRefs struct {
	files, symbols map[string]bool
}

func requestedRefs(q RecallQuery) queryRefs {
	refs := queryRefs{files: make(map[string]bool), symbols: make(map[string]bool)}
	for _, v := range q.Files {
		refs.files[v] = true
	}
	for _, v := range q.Symbols {
		refs.symbols[v] = true
	}
	return refs
}

// overlap computes Jaccard from the references actually returned with
// this memory. The primary key guarantees each stored ref is unique.
func (q queryRefs) overlap(refs []Ref) float64 {
	matched := 0
	for _, r := range refs {
		if (r.Type == RefFile && q.files[r.Value]) || (r.Type == RefSymbol && q.symbols[r.Value]) {
			matched++
		}
	}
	if matched == 0 {
		return 0
	}
	return float64(matched) / float64(len(q.files)+len(q.symbols)+len(refs)-matched)
}

// addRefMatches finds candidate IDs through the reverse reference index.
// Only a visible match may open the relevance gate for unrelated pins.
func (e *Engine) addRefMatches(ctx context.Context, refs queryRefs, kind Kind, ids map[string]bool) (bool, error) {
	found := false
	add := func(rows *sql.Rows) error {
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids[id] = true
			found = true
		}
		return nil
	}
	const query = `SELECT r.memory_id
        FROM memory_refs AS r JOIN memories AS m ON m.id=r.memory_id
        WHERE m.status='active' AND (?='' OR m.kind=?)
          AND r.ref_type=? AND r.ref_value IN (%s)`
	if err := queryIn(ctx, e.st.DB, query, slices.Collect(maps.Keys(refs.files)), add, kind, kind, RefFile); err != nil {
		return false, err
	}
	if err := queryIn(ctx, e.st.DB, query, slices.Collect(maps.Keys(refs.symbols)), add, kind, kind, RefSymbol); err != nil {
		return false, err
	}
	return found, nil
}

// pinnedIDs returns active pinned do_not_repeat ids visible on branch (or repo-global).
func (e *Engine) pinnedIDs(ctx context.Context, branch string) ([]string, error) {
	rows, err := e.st.DB.QueryContext(ctx,
		`SELECT id FROM memories
		  WHERE pinned=1 AND status='active' AND kind='do_not_repeat'
		    AND (branch IS NULL OR branch=?)`, branch)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// baselineIDs returns active, branch-visible "cerebrum" memories — preference,
// learning, decision, (unpinned) do_not_repeat, and open todos — most-recently-
// updated first, capped at limit. It seeds an empty-query session-start recall so
// durable knowledge and open work surface without a task hint. Bugs are
// excluded: they surface just-in-time on code contact.
func (e *Engine) baselineIDs(ctx context.Context, branch string, kind Kind, limit int) ([]string, error) {
	// Defer non-pinned file/symbol-anchored learnings so they surface just-in-time
	// via post-read/post-edit or recall_memory instead of crowding SessionStart.
	rows, err := e.st.DB.QueryContext(ctx,
		`SELECT id FROM memories
		  WHERE status='active'
		    AND kind IN ('preference','learning','decision','do_not_repeat','todo')
		    AND (?='' OR kind=?)
		    AND (branch IS NULL OR branch=?)
		    AND NOT (
		      kind = 'learning'
		      AND pinned = 0
		      AND EXISTS (
		        SELECT 1 FROM memory_refs r
		         WHERE r.memory_id = memories.id
		           AND r.ref_type IN ('file','symbol')
		      )
		    )
		  ORDER BY pinned DESC, updated_at DESC, id
		  LIMIT ?`, kind, kind, branch, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// estimatedTokens is the cost of the title, a space and the body.
func (r *Record) estimatedTokens() int {
	return ledger.EstimateTokensBytes(len(r.Title) + 1 + len(r.Body))
}
