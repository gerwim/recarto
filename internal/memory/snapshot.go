package memory

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/store"
)

const metaSnapshotHash = "snapshot_hash"

// ImportStats counts committed changes from one snapshot.
type ImportStats struct {
	Inserted, Reinforced, Skipped int
}

// SnapshotSource visits records in file order. It must restart at the beginning
// on every invocation, because the store may retry a busy transaction.
type SnapshotSource func(accept func(ImportMemory) error) error

// ImportSnapshot merges a whole snapshot, including its outbox entries,
// counters and optional session-start digest, in one transaction. Explicit
// imports pass an empty digest to visit all records regardless of prior runs.
func (e *Engine) ImportSnapshot(ctx context.Context, digest string, read SnapshotSource) (ImportStats, error) {
	// Unchanged files are common and need no write lock.
	if digest != "" {
		if same, err := seenSnapshot(ctx, e.st.DB, digest); same || err != nil {
			return ImportStats{}, err
		}
	}
	var stats ImportStats
	err := e.st.WriteTx(ctx, func(c store.Conn) error {
		stats = ImportStats{}
		if digest != "" {
			// A concurrent session may have imported the file while we waited.
			if same, err := seenSnapshot(ctx, c, digest); same || err != nil {
				return err
			}
		}

		err := read(func(im ImportMemory) error {
			outcome, _, err := e.mergeSnapshotRecord(ctx, c, im)
			if err != nil {
				return err
			}
			switch outcome {
			case ImportInserted:
				stats.Inserted++
			case ImportReinforced:
				stats.Reinforced++
			case ImportSkipped:
				stats.Skipped++
			}
			return nil
		})
		if err != nil {
			return err
		}
		if n := stats.Inserted + stats.Reinforced; n != 0 {
			if err := ledger.IncrIn(ctx, c, "lifetime", "memories_recorded", int64(n)); err != nil {
				return err
			}
		}
		if digest != "" {
			_, err = c.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?)
				ON CONFLICT(key) DO UPDATE SET value=excluded.value`, metaSnapshotHash, digest)
		}
		return err
	})
	if err != nil {
		return ImportStats{}, err
	}
	return stats, nil
}

func seenSnapshot(ctx context.Context, c store.Conn, digest string) (bool, error) {
	var prev string
	err := c.QueryRowContext(ctx, `SELECT value FROM meta WHERE key=?`, metaSnapshotHash).Scan(&prev)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return prev == digest, err
}
