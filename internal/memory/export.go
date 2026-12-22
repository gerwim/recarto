package memory

import (
	"context"
	"database/sql"

	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// AllRecords returns every stored memory (any status), with refs, ordered by
// id. Unlike List (which defaults to status='active'), this is for the
// full-history CLI export (recarto export): archived/done/superseded rows are
// part of a machine's exported history too, not just its currently-recalled
// set.
func (e *Engine) AllRecords(ctx context.Context) ([]*Record, error) {
	return e.readRecords(ctx, true, selectMemoriesSQL+` ORDER BY id`)
}

// AllTombstones returns every recorded delete tombstone this store knows
// about, regardless of pushed, as wire records. Unlike PendingTombstones
// (which filters to pushed=0, the local push queue), the full-history export
// must ship every tombstone — including ones already confirmed pushed by
// ordinary sync — so a bulk-imported archive can delete rows a fresh server
// bucket never saw tombstoned.
func (e *Engine) AllTombstones(ctx context.Context) ([]syncwire.Record, error) {
	return readTombstones(ctx, e.st.DB, `SELECT id, deleted_at FROM memory_tombstones ORDER BY id`)
}

func readTombstones(ctx context.Context, c store.Conn, query string, args ...any) ([]syncwire.Record, error) {
	var out []syncwire.Record
	err := walkTombstones(ctx, c, query, func(record syncwire.Record) error {
		out = append(out, record)
		return nil
	}, args...)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func walkTombstones(ctx context.Context, c store.Conn, query string, visit func(syncwire.Record) error, args ...any) error {
	return store.ReadRows(ctx, c, query, func(rows *sql.Rows) error {
		for rows.Next() {
			rec := syncwire.Record{Deleted: true}
			if err := rows.Scan(&rec.ID, &rec.UpdatedAt); err != nil {
				return err
			}
			if err := visit(rec); err != nil {
				return err
			}
		}
		return nil
	}, args...)
}

// WalkActive visits active memories in ID order for the portable team
// snapshot. Refs use the same read snapshot as the memories.
func (e *Engine) WalkActive(ctx context.Context, visit func(*Record) error) error {
	return e.st.ReadTx(ctx, func(c store.Conn) error {
		return walkRecords(ctx, c, true, visit)
	})
}

// WalkHistory visits all records, then all tombstones, in one snapshot.
// A concurrent edit cannot change later pages or contribute a deletion
// from a different version of the store.
func (e *Engine) WalkHistory(ctx context.Context, visit func(syncwire.Record) error) error {
	return e.st.ReadTx(ctx, func(c store.Conn) error {
		if err := walkRecords(ctx, c, false, func(r *Record) error {
			return visit(ToWireRecord(r))
		}); err != nil {
			return err
		}
		return walkTombstones(ctx, c, `SELECT id, deleted_at FROM memory_tombstones ORDER BY id`, visit)
	})
}

const exportPageSize = 128

func walkRecords(ctx context.Context, c store.Conn, activeOnly bool, visit func(*Record) error) error {
	// Seek after each page instead of buffering the store or repeatedly
	// scanning previous rows with OFFSET.
	query := selectMemoriesSQL
	if activeOnly {
		query += ` WHERE status='active'`
	}
	const order = ` ORDER BY id LIMIT ?`
	page := query + order
	args := []any{exportPageSize}
	if activeOnly {
		query += ` AND id>?`
	} else {
		query += ` WHERE id>?`
	}
	for {
		recs, err := readRecordsTx(ctx, c, !activeOnly, page, args...)
		if err != nil {
			return err
		}
		if len(recs) == 0 {
			return nil
		}
		last := recs[len(recs)-1].ID
		for _, r := range recs {
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := visit(r); err != nil {
				return err
			}
		}
		if len(recs) < exportPageSize {
			return nil
		}
		page, args = query+order, []any{last, exportPageSize}
	}
}
