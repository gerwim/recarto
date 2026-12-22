package store

import (
	"context"

	"github.com/gerwim/recarto/internal/memtext"
)

// backfillBugCauses is shared by the schema upgrade and repair of a
// pre-upgrade store. Keep even inactive records ready for reactivation.
// Updating only search_text preserves identity, timestamps and sync state.
func backfillBugCauses(ctx context.Context, c Conn) (bool, error) {
	var changed bool
	var after int64
	for {
		batch, last, err := bugSearchBatch(ctx, c, after)
		if err != nil {
			return false, err
		}
		for _, doc := range batch {
			// A repeated term can change the embedding even if its lexical
			// representation already existed in the error or fix.
			if _, err := c.ExecContext(ctx, `DELETE FROM memory_vectors WHERE memory_id=?`, doc.id); err != nil {
				return false, err
			}
			if !doc.changed {
				continue
			}
			if _, err := c.ExecContext(ctx, `UPDATE memories SET search_text=? WHERE id=?`, doc.text, doc.id); err != nil {
				return false, err
			}
			changed = true
		}
		if last == 0 {
			return changed, nil
		}
		after = last
	}
}

type bugSearchUpdate struct {
	id, text string
	changed  bool
}

// Read one bounded page before writing on the same connection.
func bugSearchBatch(ctx context.Context, c Conn, after int64) ([]bugSearchUpdate, int64, error) {
	const page = 128
	rows, err := c.QueryContext(ctx, `SELECT rowid,id,search_text,extra FROM memories
		WHERE kind='bug' AND extra!='{}' AND rowid>? ORDER BY rowid LIMIT ?`, after, page)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = rows.Close() }()
	var updates []bugSearchUpdate
	var count int
	var rowid int64
	var id, text, extra string
	for rows.Next() {
		if err := rows.Scan(&rowid, &id, &text, &extra); err != nil {
			return nil, 0, err
		}
		count++
		if cause := memtext.Cause(extra); cause != "" {
			extended := memtext.Extend(text, cause)
			updates = append(updates, bugSearchUpdate{id: id, text: extended, changed: extended != text})
		}
	}
	if count < page {
		rowid = 0
	}
	return updates, rowid, rows.Err()
}

func migrateBugSearch(ctx context.Context, c Conn) error {
	changed, err := backfillBugCauses(ctx, c)
	if err != nil || !changed {
		return err
	}
	// The FTS table has no secondary index on memory_id. Rebuild once
	// instead of scanning it for each changed document.
	if _, err := c.ExecContext(ctx, `DELETE FROM memories_fts`); err != nil {
		return err
	}
	return populateMemoryFTS(ctx, c)
}

// Superseded, archived and otherwise terminal rows stay out of lexical recall.
func populateMemoryFTS(ctx context.Context, c Conn) error {
	_, err := c.ExecContext(ctx, `INSERT INTO memories_fts(memory_id,search_text)
		SELECT id,search_text FROM memories WHERE status='active'`)
	return err
}
