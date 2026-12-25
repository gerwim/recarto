package memory

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

// Compaction tuning. These are policy defaults (not empirically optimized) and
// are overridable per call (BudgetTokens) or, for the rest, by editing here.
const (
	// DefaultBudgetTokens is the live-set token budget. Deliberately generous:
	// normal/quiet repos stay well under it and never evict — eviction is a
	// safety valve against runaway growth, not routine behavior.
	DefaultBudgetTokens = 250_000

	halfLifeStdEpochs  = 30.0 // preference / learning / todo
	archiveGraceEpochs = 30   // archived -> hard-deleted after this many epochs

	defaultDedupBuckets = 1000 // dedup sweep work budget per pass (cursor resumes)

	minIntervalMs = int64(60 * 60 * 1000) // 1h: gate so epoch ~= active sessions
)

// meta keys owned by compaction.
const (
	metaActivityEpoch = "compact_activity_epoch"
	metaLastRunAt     = "compact_last_run_at"
	metaDedupCursor   = "dedup_sweep_cursor" // "band,hash" of last processed bucket
	metaLease         = "compact_lease"      // observed for compatibility with older processes
)

// getMetaInt reads an integer meta value via q (a *sql.DB or a tx Conn), or def
// if the key is absent or unparseable.
func getMetaInt(ctx context.Context, q store.Conn, key string, def int64) (int64, error) {
	var s string
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	n, perr := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if perr != nil {
		return def, nil
	}
	return n, nil
}

// setMetaInt upserts an integer meta value on the given connection.
func setMetaInt(ctx context.Context, c store.Conn, key string, v int64) error {
	return setMetaStr(ctx, c, key, strconv.FormatInt(v, 10))
}

// getMetaStr reads a string meta value, or def if absent.
func getMetaStr(ctx context.Context, q store.Conn, key, def string) (string, error) {
	var s string
	err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, key).Scan(&s)
	if errors.Is(err, sql.ErrNoRows) {
		return def, nil
	}
	if err != nil {
		return def, err
	}
	return s, nil
}

// setMetaStr upserts a string meta value on the given connection. It is the
// single owner of the meta UPSERT SQL (setMetaInt formats then delegates here).
func setMetaStr(ctx context.Context, c store.Conn, key, v string) error {
	_, err := c.ExecContext(ctx,
		`INSERT INTO meta(key, value) VALUES (?, ?)
		 ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, v)
	return err
}

// Epoch returns the current activity epoch (>= 1). The epoch is a logical clock
// that advances once per gated compaction pass (~once per active session), so
// "staleness" is measured in engagement rather than wall-clock time.
func (e *Engine) Epoch(ctx context.Context) (int64, error) {
	return getMetaInt(ctx, e.st.DB, metaActivityEpoch, 1)
}

// deleteMemoryRows removes the lexical index entries for ids then deletes the
// memory rows (CASCADE clears memory_refs + memory_minhash). Runs on the
// caller's transaction connection.
func (e *Engine) deleteMemoryRows(ctx context.Context, c store.Conn, ids []string) error {
	if err := e.deleteLexical(ctx, c, ids); err != nil {
		return err
	}
	return execIn(ctx, c, `DELETE FROM memories WHERE id IN (%s)`, ids)
}

// CompactOptions configures a compaction pass.
type CompactOptions struct {
	Force        bool // bypass the min-interval gate
	DryRun       bool // compute the report without writing; read-only preview of the next epoch
	BudgetTokens int  // 0 -> DefaultBudgetTokens
	SyncEnabled  bool // defer maintenance of queued changes until acknowledged
}

// CompactReport summarizes a pass.
type CompactReport struct {
	Ran              bool
	Epoch            int64
	SupersededGCd    int
	Archived         int
	Deduped          int
	ArchiveGCd       int
	LiveTokensBefore int
	LiveTokensAfter  int
	Budget           int
}

// Compact holds the store's writer lock from gate through commit.
// There is no separate lease to expire, clear after cancellation or lose
// during a long merge. Dry runs use the same plan on a read-only snapshot.
func (e *Engine) Compact(ctx context.Context, opts CompactOptions) (CompactReport, error) {
	if opts.BudgetTokens <= 0 {
		opts.BudgetTokens = DefaultBudgetTokens
	}
	run := e.st.WriteTx
	if opts.DryRun {
		run = e.st.ReadTx
	}
	var rep CompactReport
	err := run(ctx, func(c store.Conn) error {
		now := e.clk.Now().UnixMilli()
		if !opts.DryRun {
			skip, err := skipCompact(ctx, c, now, opts.Force)
			if err != nil {
				return err
			}
			if skip {
				rep = CompactReport{}
				return nil
			}
		}
		epoch, err := getMetaInt(ctx, c, metaActivityEpoch, 1)
		if err != nil {
			return err
		}
		plan, err := planCompact(ctx, c, opts, epoch+1, now)
		if err != nil {
			return err
		}
		rep = plan.report
		if opts.DryRun {
			return nil
		}
		return e.applyCompact(ctx, c, plan, now)
	})
	if err != nil {
		return CompactReport{}, err
	}
	return rep, nil
}

func skipCompact(ctx context.Context, c store.Conn, now int64, force bool) (bool, error) {
	if !force {
		last, err := getMetaInt(ctx, c, metaLastRunAt, 0)
		if err != nil {
			return false, err
		}
		if last != 0 && now-last < minIntervalMs {
			return true, nil
		}
	}
	// Previous releases performed their work in multiple transactions.
	until, err := getMetaInt(ctx, c, metaLease, 0)
	return now < until, err
}

type compactPlan struct {
	report          CompactReport
	remove, archive []string
	sweep           dedupPlan
}

func planCompact(ctx context.Context, c store.Conn, opts CompactOptions, epoch, now int64) (compactPlan, error) {
	plan := compactPlan{report: CompactReport{Ran: true, Epoch: epoch, Budget: opts.BudgetTokens}}
	old, err := collectGarbage(ctx, c, epoch, opts.SyncEnabled)
	if err != nil {
		return plan, err
	}
	plan.report.SupersededGCd = len(old.superseded)
	plan.report.ArchiveGCd = len(old.archived)
	plan.remove = append(old.superseded, old.archived...)
	active, err := loadActive(ctx, c, opts.SyncEnabled)
	if err != nil {
		return plan, err
	}
	plan.report.LiveTokensBefore = active.tokens()
	plan.sweep, err = planDedup(ctx, c, active, defaultDedupBuckets, now)
	if err != nil {
		return plan, err
	}
	plan.report.Deduped = plan.sweep.removed
	plan.archive, plan.report.LiveTokensAfter = active.evictions(epoch, now, opts.BudgetTokens)
	plan.report.Archived = len(plan.archive) + plan.sweep.disputed
	return plan, nil
}

type garbage struct{ superseded, archived []string }

func collectGarbage(ctx context.Context, c store.Conn, epoch int64, protectPending bool) (garbage, error) {
	query := `SELECT id,status FROM memories m
 WHERE (status='superseded' OR (status='archived' AND pinned=0 AND archived_epoch<?))`
	if protectPending {
		query += ` AND NOT EXISTS(SELECT 1 FROM memory_sync_outbox WHERE memory_id=m.id)`
	}
	var old garbage
	err := store.ReadRows(ctx, c, query, func(rows *sql.Rows) error {
		for rows.Next() {
			var id, status string
			if err := rows.Scan(&id, &status); err != nil {
				return err
			}
			if status == "superseded" {
				old.superseded = append(old.superseded, id)
			} else {
				old.archived = append(old.archived, id)
			}
		}
		return nil
	}, epoch-archiveGraceEpochs)
	return old, err
}

func (e *Engine) applyCompact(ctx context.Context, c store.Conn, p compactPlan, now int64) error {
	r := p.report
	if err := e.deleteMemoryRows(ctx, c, p.remove); err != nil {
		return err
	}
	if err := e.applyDedup(ctx, c, p.sweep, r.Epoch, now); err != nil {
		return err
	}
	if err := e.archiveRows(ctx, c, p.archive, r.Epoch, now); err != nil {
		return err
	}
	if err := setMetaInt(ctx, c, metaActivityEpoch, r.Epoch); err != nil {
		return err
	}
	if err := setMetaInt(ctx, c, metaLastRunAt, now); err != nil {
		return err
	}
	for _, counter := range []struct {
		name string
		n    int
	}{
		{"compactions", 1}, {"memories_archived", r.Archived},
		{"memories_deduped", r.Deduped}, {"memories_gc", len(p.remove)},
	} {
		if counter.n > 0 {
			if err := ledger.IncrIn(ctx, c, "lifetime", counter.name, int64(counter.n)); err != nil {
				return err
			}
		}
	}
	return nil
}
