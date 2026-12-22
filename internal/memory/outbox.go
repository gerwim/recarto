package memory

import (
	"context"
	"database/sql"
	"errors"

	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// ToWireRecord converts a stored Record to its wire shape, for the pull/push
// read paths (PendingPush and the sync server's changes handler).
func ToWireRecord(r *Record) syncwire.Record {
	refs := make([]syncwire.Ref, 0, len(r.Refs))
	for _, ref := range r.Refs {
		refs = append(refs, syncwire.Ref{Type: string(ref.Type), Value: ref.Value, AnchorHash: ref.AnchorHash})
	}
	var votes []syncwire.Vote
	if len(r.Votes) > 0 {
		votes = make([]syncwire.Vote, 0, len(r.Votes))
		for _, v := range r.Votes {
			votes = append(votes, syncwire.Vote{
				SessionID: v.SessionID,
				Verdict:   string(v.Verdict),
				Reason:    v.Reason,
				At:        v.At,
			})
		}
	}
	return syncwire.Record{
		ID: r.ID, Kind: string(r.Kind), Title: r.Title, Body: r.Body, Refs: refs,
		Branch: r.Branch, Author: r.Author, Source: r.Source,
		Confidence: r.Confidence, ReinforcementCount: r.ReinforcementCount, Pinned: r.Pinned,
		Status: r.Status, SupersededBy: r.SupersededBy, SupersedesID: r.SupersedesID,
		Votes: votes, DisputeArchived: r.DisputeArchived, Extra: r.Extra,
		CreatedAt: r.CreatedAt, UpdatedAt: r.UpdatedAt,
	}
}

// markDirty records id as having a locally-authored change not yet confirmed
// pushed. It is called ONLY from local-authoring write paths (Record, Rate,
// ImportMemory, the dedup merge's canonical bump) — never from SyncApply.
func (e *Engine) markDirty(ctx context.Context, c store.Conn, id string, updatedAt int64) error {
	_, err := c.ExecContext(ctx,
		`INSERT INTO memory_sync_outbox(memory_id, updated_at) VALUES (?,?)
		 ON CONFLICT(memory_id) DO UPDATE SET updated_at = MAX(memory_sync_outbox.updated_at + 1, excluded.updated_at)`,
		id, updatedAt)
	return err
}

// IDVersion pairs a memory id with the outbox/tombstone version it was read
// at (memory_sync_outbox.updated_at, or memory_tombstones.deleted_at). Both
// ClearPushed and MarkTombstonesPushed require these rather than bare ids so
// they can guard against a push race: a long-lived `recarto serve` process
// can have a write land on id X (re-dirtying it, or re-tombstoning it — see
// upsertTombstone) WHILE an earlier push of X's outbox/tombstone snapshot is
// still in flight over HTTP. If the clear/mark-pushed step only matched on
// id, it would delete/flag the NEW row that arrived after the snapshot was
// taken, silently dropping a locally-authored change that was never actually
// sent. Matching "id AND version <= the version that was actually pushed"
// makes the clear a no-op whenever a newer write raced ahead of it, leaving
// that newer version queued for the next cycle instead.
type IDVersion struct {
	ID      string
	Version int64
}

// PendingPushItem is one PendingPush result: the wire record ready to POST,
// paired with the memory_sync_outbox version it was read at (for ClearPushed).
type PendingPushItem struct {
	Record  syncwire.Record
	Version int64
}

// Keep each version paired with exactly the content being pushed. Read
// the outbox first so an idle session need not scan all memories.
const pendingPushSQL = `
	SELECT m.*, o.updated_at FROM memory_sync_outbox o
	CROSS JOIN (` + selectMemoriesSQL + `) m ON m.id=o.memory_id`

// PendingPush takes one read snapshot for the queued records and their
// references and votes. A concurrent edit remains queued for the next push.
func (e *Engine) PendingPush(ctx context.Context) ([]PendingPushItem, error) {
	return e.readOutbox(ctx, 0, pendingPushSQL+` ORDER BY o.memory_id`)
}

// WalkPending visits bounded pages of notes, then deletions. Each page
// has one kind of queue entry and holds no database locks during send.
// A later edit to an already visited id stays queued for the next cycle.
func (e *Engine) WalkPending(ctx context.Context, limit int, send func([]PendingPushItem) error) error {
	if limit <= 0 {
		return errors.New("memory: invalid sync page size")
	}
	var notesEnd, deletesEnd string
	err := e.st.DB.QueryRowContext(ctx, `SELECT
  COALESCE((SELECT MAX(memory_id) FROM memory_sync_outbox),''),
  COALESCE((SELECT MAX(id) FROM memory_tombstones WHERE pushed=0),'')`).Scan(&notesEnd, &deletesEnd)
	if err != nil {
		return err
	}
	// Stop after about 4 MiB of raw text as well as limiting record count.
	// Always include the first record so one large note can make progress.
	const pageBytes = 4 << 20
	for after := ""; after < notesEnd; {
		items, err := e.readOutbox(ctx, pageBytes, pendingPushSQL+`
     WHERE o.memory_id>? AND o.memory_id<=? ORDER BY o.memory_id LIMIT ?`, after, notesEnd, limit)
		if err != nil {
			return err
		}
		if len(items) == 0 {
			break
		}
		after = items[len(items)-1].Record.ID
		if err := send(items); err != nil {
			return err
		}
	}
	for after := ""; after < deletesEnd; {
		tombs, err := readTombstones(ctx, e.st.DB, `SELECT id, deleted_at FROM memory_tombstones
    WHERE pushed=0 AND id>? AND id<=? ORDER BY id LIMIT ?`, after, deletesEnd, limit)
		if err != nil {
			return err
		}
		if len(tombs) == 0 {
			break
		}
		after = tombs[len(tombs)-1].ID
		items := make([]PendingPushItem, len(tombs))
		for i, tomb := range tombs {
			items[i] = PendingPushItem{Record: tomb, Version: tomb.UpdatedAt}
		}
		if err := send(items); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) readOutbox(ctx context.Context, maxBytes int, query string, args ...any) ([]PendingPushItem, error) {
	var recs []*Record
	var versions []int64
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		err := store.ReadRows(ctx, c, query, func(rows *sql.Rows) error {
			used := 0
			for rows.Next() {
				var version int64
				rec, err := scanMemory(rows, &version)
				if err != nil {
					return err
				}
				recs = append(recs, rec)
				versions = append(versions, version)
				used += len(rec.Title) + len(rec.Body)
				if maxBytes > 0 && used >= maxBytes {
					break
				}
			}
			return nil
		}, args...)
		if err != nil {
			return err
		}
		if err := loadRefs(ctx, c, recs); err != nil {
			return err
		}
		return loadVotes(ctx, c, recs)
	})
	if err != nil {
		return nil, err
	}
	out := make([]PendingPushItem, len(recs))
	for i, r := range recs {
		out[i] = PendingPushItem{Record: ToWireRecord(r), Version: versions[i]}
	}
	return out, nil
}

// ClearPushed removes an outbox entry after a confirmed push, but ONLY when
// the outbox row's version has not advanced past what was actually pushed
// (see IDVersion) — a race guard against a write landing on the same id while
// the push that read versions was still in flight.
func (e *Engine) ClearPushed(ctx context.Context, versions []IDVersion) error {
	return e.acknowledge(ctx, versions, `DELETE FROM memory_sync_outbox WHERE memory_id=? AND updated_at<=?`)
}

// PendingTombstones returns locally-authored deletes (memory_tombstones rows
// with pushed=0) as wire tombstone records ready to push. Each record's
// UpdatedAt IS the tombstone's version (deleted_at) — MarkTombstonesPushed
// expects it back unchanged as the guard version.
func (e *Engine) PendingTombstones(ctx context.Context) ([]syncwire.Record, error) {
	return readTombstones(ctx, e.st.DB, `SELECT id, deleted_at FROM memory_tombstones WHERE pushed=0 ORDER BY id`)
}

// MarkTombstonesPushed flips pushed=1 after a confirmed push, but ONLY when
// the tombstone's deleted_at has not advanced past the version that was
// actually pushed (see IDVersion) — guards against a newer local delete (or a
// remote tombstone learned via a concurrent Pull) racing an in-flight push of
// an older tombstone for the same id.
func (e *Engine) MarkTombstonesPushed(ctx context.Context, versions []IDVersion) error {
	return e.acknowledge(ctx, versions, `UPDATE memory_tombstones SET pushed=1 WHERE id=? AND deleted_at<=?`)
}

func (e *Engine) acknowledge(ctx context.Context, versions []IDVersion, query string) error {
	if len(versions) == 0 {
		return nil
	}
	return e.st.WriteTx(ctx, func(c store.Conn) (err error) {
		stmt, err := c.PrepareContext(ctx, query)
		if err != nil {
			return err
		}
		defer func() {
			if closeErr := stmt.Close(); err == nil {
				err = closeErr
			}
		}()
		for _, v := range versions {
			if _, err := stmt.ExecContext(ctx, v.ID, v.Version); err != nil {
				return err
			}
		}
		return nil
	})
}
