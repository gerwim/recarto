package memory

import (
	"cmp"
	"context"
	"database/sql"
	"math"
	"slices"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

// evictable reports whether a kind may be archived by decay. do_not_repeat is
// pinned; decision and bug carry durable rationale/fix history and are exempt
// (they can still be deduped). preference/learning decay, and so do todos:
// an untouched todo fades (reinforcing it via a near-dup record refreshes it).
func evictable(k Kind) bool {
	switch k {
	case KindPreference, KindLearning, KindTodo:
		return true
	}
	return false
}

// halfLifeEpochs is the decay half-life (in activity epochs) for a kind. Only
// evictable kinds (preference/learning/todo) are ever scored; they share one
// half-life.
func halfLifeEpochs(Kind) float64 {
	return halfLifeStdEpochs
}

// relevance scores an eviction candidate; lower = more evictable. Decay is
// exponential in epochs-since-last-used, boosted by reinforcement and scaled by
// confidence. It only RANKS what to evict when over budget — it never by itself
// triggers eviction.
func relevance(k Kind, ageEpochs float64, reinforcement int, confidence float64) float64 {
	if ageEpochs < 0 {
		ageEpochs = 0
	}
	decay := math.Exp(-ageEpochs / halfLifeEpochs(k))
	return decay * (1 + math.Log1p(float64(reinforcement))) * confidence
}

func evictionScore(c candidate, epoch, nowMs int64) float64 {
	score := relevance(c.kind, float64(epoch-c.lastUsedEpoch), c.reinforcement, c.confidence)
	if c.upvoteCount > 0 {
		score *= 1.0 + math.Log1p(float64(c.upvoteCount))
	}
	if c.lastVerifiedAt > 0 {
		elapsed := max(int64(0), nowMs-c.lastVerifiedAt)
		score *= 1.0 + 0.5*math.Exp(-float64(elapsed)/recencyHalfLifeMs)
	}
	if c.noiseCount >= 2 && c.upvoteCount == 0 {
		score *= 0.25
	}
	if (c.kind == KindLearning || c.kind == KindTodo) && !c.pinned && c.recallCount >= 20 && c.upvoteCount == 0 {
		score *= 0.50
	}
	return score
}

// candidate is an in-memory snapshot of an active row used for budgeting/eviction.
type candidate struct {
	id                   string
	kind                 Kind
	tokens               int
	lastUsedEpoch        int64
	reinforcement        int
	confidence           float64
	pinned               bool
	recallCount          int
	upvoteCount          int
	noiseCount           int
	lastVerifiedAt       int64
	createdAt, updatedAt int64
	pending              bool
}

// Match Record.estimatedTokens without transferring the full text of every
// note. octet_length also counts multibyte runes and embedded NULs correctly.
const tokenBytesSQL = `octet_length(title)+1+octet_length(body)`

// Usage describes the live memory set at a compaction epoch.
type Usage struct {
	Active               map[Kind]int
	LiveTokens, Archived int
	Epoch                int64
}

// ReadUsage reads memory counts and token estimates on the caller's
// connection so the CLI can include graph, ledger and sync state from
// the same snapshot.
func ReadUsage(ctx context.Context, c store.Conn) (Usage, error) {
	var u Usage
	var err error
	u.Epoch, err = getMetaInt(ctx, c, metaActivityEpoch, 1)
	if err != nil {
		return Usage{}, err
	}
	if err := c.QueryRowContext(ctx, `SELECT count(*) FROM memories WHERE status='archived'`).Scan(&u.Archived); err != nil {
		return Usage{}, err
	}
	u.Active = make(map[Kind]int)
	u.LiveTokens, err = liveTokens(ctx, c, u.Active)
	return u, err
}

// LiveTokens is the estimated token size of the active memory set.
func (e *Engine) LiveTokens(ctx context.Context) (int, error) {
	return liveTokens(ctx, e.st.DB, nil)
}

func liveTokens(ctx context.Context, c store.Conn, counts map[Kind]int) (int, error) {
	total := 0
	err := store.ReadRows(ctx, c, `SELECT kind, `+tokenBytesSQL+` FROM memories WHERE status='active'`, func(rows *sql.Rows) error {
		for rows.Next() {
			var kind Kind
			var size int
			if err := rows.Scan(&kind, &size); err != nil {
				return err
			}
			total += ledger.EstimateTokensBytes(size)
			if counts != nil {
				counts[kind]++
			}
		}
		return nil
	})
	return total, err
}

// Keep the live set in memory while planning. It contains only scalar
// metadata. Read text later, and only for potential duplicates.
type liveSet map[string]*candidate

func loadActive(ctx context.Context, c store.Conn, protectPending bool) (liveSet, error) {
	pending := "0"
	if protectPending {
		pending = `EXISTS(SELECT 1 FROM memory_sync_outbox WHERE memory_id=m.id)`
	}
	active := liveSet{}
	err := store.ReadRows(ctx, c, `SELECT id,kind,`+tokenBytesSQL+`,last_used_epoch, reinforcement_count, confidence, pinned,
          recall_count, upvote_count, noise_count, last_verified_at, created_at, updated_at, `+pending+`
     FROM memories m WHERE status='active'`, func(rows *sql.Rows) error {
		for rows.Next() {
			var row candidate
			var size int
			if err := rows.Scan(&row.id, &row.kind, &size, &row.lastUsedEpoch, &row.reinforcement,
				&row.confidence, &row.pinned, &row.recallCount, &row.upvoteCount, &row.noiseCount,
				&row.lastVerifiedAt, &row.createdAt, &row.updatedAt, &row.pending); err != nil {
				return err
			}
			row.tokens = ledger.EstimateTokensBytes(size)
			active[row.id] = &row
		}
		return nil
	})
	return active, err
}

func (active liveSet) tokens() int {
	total := 0
	for _, row := range active {
		total += row.tokens
	}
	return total
}

// Eviction is triggered only when over budget. Score each candidate once,
// after accounting for the duplicates already removed by the plan.
func (active liveSet) evictions(epoch, now int64, budget int) ([]string, int) {
	after := active.tokens()
	if after <= budget {
		return nil, after
	}
	type ranked struct {
		row   *candidate
		score float64
	}
	var eligible []ranked
	for _, row := range active {
		if evictable(row.kind) && !row.pinned && !row.pending {
			eligible = append(eligible, ranked{row, evictionScore(*row, epoch, now)})
		}
	}
	slices.SortFunc(eligible, func(a, b ranked) int {
		return cmp.Or(cmp.Compare(a.score, b.score), cmp.Compare(a.row.id, b.row.id))
	})
	var ids []string
	for _, r := range eligible {
		if after <= budget {
			break
		}
		ids = append(ids, r.row.id)
		after -= r.row.tokens
	}
	return ids, after
}

// Update the lexical index only for rows actually archived. In particular,
// a pin or an exempt kind must never lose its search entry.
func (e *Engine) archiveRows(ctx context.Context, c store.Conn, ids []string, epoch, now int64) error {
	var archived []string
	err := queryIn(ctx, c, `UPDATE memories
     SET status='archived',archived_epoch=?,updated_at=MAX(updated_at+1,?)
     WHERE status='active' AND pinned=0 AND kind IN ('preference','learning','todo')
       AND id IN (%s) RETURNING id`, ids, func(rows *sql.Rows) error {
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			archived = append(archived, id)
		}
		return nil
	}, epoch, now)
	if err != nil {
		return err
	}
	return e.deleteLexical(ctx, c, archived)
}
