package memory

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// Field order is shared by ordinary reads and the outbox join.
const selectMemoriesSQL = `
SELECT id, kind, title, body, search_text, created_at, updated_at,
       COALESCE(branch,''), COALESCE(worktree,''), author, source, confidence,
       reinforcement_count, pinned, status, COALESCE(superseded_by,''), simhash, extra,
       supersedes_id, upvote_count, noise_count, downvote_count,
       last_verified_at, disputed_at, dispute_reason, active_dispute_count,
       dispute_archived, recall_count
  FROM memories`

// scanMemory reads one row. The outbox appends a version that must be
// paired with exactly this version of the memory and its child rows.
func scanMemory(rows *sql.Rows, version *int64) (*Record, error) {
	var r Record
	var extra string
	var sim int64
	var pinned, disputeArchived int
	dest := []any{&r.ID, &r.Kind, &r.Title, &r.Body, &r.SearchText,
		&r.CreatedAt, &r.UpdatedAt, &r.Branch, &r.Worktree, &r.Author, &r.Source,
		&r.Confidence, &r.ReinforcementCount, &pinned, &r.Status, &r.SupersededBy,
		&sim, &extra, &r.SupersedesID, &r.UpvoteCount, &r.NoiseCount, &r.DownvoteCount,
		&r.LastVerifiedAt, &r.DisputedAt, &r.DisputeReason, &r.ActiveDisputeCount,
		&disputeArchived, &r.RecallCount, version}
	if version == nil {
		dest = dest[:len(dest)-1]
	}
	if err := rows.Scan(dest...); err != nil {
		return nil, err
	}
	r.Pinned = pinned != 0
	r.DisputeArchived = disputeArchived != 0
	r.SimHash = uint64(sim)
	if extra != "" && extra != "{}" {
		if err := json.Unmarshal([]byte(extra), &r.Extra); err != nil {
			return nil, fmt.Errorf("decode metadata for memory %q: %w", r.ID, err)
		}
	}
	return &r, nil
}

func collectMemories(out *[]*Record) func(*sql.Rows) error {
	return func(rows *sql.Rows) error {
		for rows.Next() {
			r, err := scanMemory(rows, nil)
			if err != nil {
				return err
			}
			*out = append(*out, r)
		}
		return nil
	}
}

// readRecords takes one snapshot of each row and its references and
// optional votes. A concurrent edit can be visible in all or none of them.
func (e *Engine) readRecords(ctx context.Context, votes bool, query string, args ...any) ([]*Record, error) {
	var recs []*Record
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		var err error
		recs, err = readRecordsTx(ctx, c, votes, query, args...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return recs, nil
}

func readRecordsTx(ctx context.Context, c store.Conn, votes bool, query string, args ...any) ([]*Record, error) {
	var recs []*Record
	if err := store.ReadRows(ctx, c, query, collectMemories(&recs), args...); err != nil {
		return nil, err
	}
	if err := loadRefs(ctx, c, recs); err != nil {
		return nil, err
	}
	if votes {
		if err := loadVotes(ctx, c, recs); err != nil {
			return nil, err
		}
	}
	return recs, nil
}

func (e *Engine) loadByIDs(ctx context.Context, idset map[string]bool) ([]*Record, error) {
	if len(idset) == 0 {
		return nil, nil
	}
	ids := slices.Sorted(maps.Keys(idset))
	var recs []*Record
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		var err error
		recs, err = loadByIDsTx(ctx, c, ids)
		return err
	})
	if err != nil {
		return nil, err
	}
	return recs, nil
}

func loadByIDsTx(ctx context.Context, c store.Conn, ids []string) ([]*Record, error) {
	recs := make([]*Record, 0, len(ids))
	if err := queryIn(ctx, c, selectMemoriesSQL+` WHERE id IN (%s) ORDER BY id`, ids, collectMemories(&recs)); err != nil {
		return nil, err
	}
	if err := loadRefs(ctx, c, recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// ReadSyncRecords loads the complete wire representation of a page in the
// caller's read transaction. The caller owns change order and tombstones.
func ReadSyncRecords(ctx context.Context, c store.Conn, ids []string) (map[string]syncwire.Record, error) {
	recs, err := loadByIDsTx(ctx, c, ids)
	if err != nil {
		return nil, err
	}
	if err = loadVotes(ctx, c, recs); err != nil {
		return nil, err
	}
	byID := make(map[string]syncwire.Record, len(recs))
	for _, r := range recs {
		byID[r.ID] = ToWireRecord(r)
	}
	return byID, nil
}

// queryIn closes each reader before starting the next batch.
func queryIn(ctx context.Context, c store.Conn, query string, values []string, read func(*sql.Rows) error, leading ...any) error {
	return bindIDs(query, values, leading, func(stmt string, args []any) error {
		return store.ReadRows(ctx, c, stmt, read, args...)
	})
}

func execIn(ctx context.Context, c store.Conn, query string, values []string, leading ...any) error {
	return bindIDs(query, values, leading, func(stmt string, args []any) error {
		_, err := c.ExecContext(ctx, stmt, args...)
		return err
	})
}

// One %s in the SQL template expands to a bounded list of placeholders.
// All values, including any leading parameters, are bound.
func bindIDs(query string, values []string, leading []any, run func(string, []any) error) error {
	for chunk := range slices.Chunk(values, 500) {
		args := make([]any, len(leading), len(leading)+len(chunk))
		copy(args, leading)
		for _, v := range chunk {
			args = append(args, v)
		}
		stmt := fmt.Sprintf(query, strings.Repeat("?,", len(chunk)-1)+"?")
		if err := run(stmt, args); err != nil {
			return err
		}
	}
	return nil
}

// loadRelated reads the children of a set of memories in index order.
// Keeping refs and votes separate avoids multiplying rows on a join.
func loadRelated[T any](ctx context.Context, c store.Conn, recs []*Record, query string,
	scan func(*sql.Rows) (string, T, error), attach func(*Record, []T)) error {
	groups := make(map[string][]T, len(recs))
	ids := make([]string, 0, len(recs))
	for _, r := range recs {
		if _, ok := groups[r.ID]; !ok {
			ids = append(ids, r.ID)
			groups[r.ID] = nil
		}
	}
	err := queryIn(ctx, c, query, ids, func(rows *sql.Rows) error {
		for rows.Next() {
			id, item, err := scan(rows)
			if err != nil {
				return err
			}
			groups[id] = append(groups[id], item)
		}
		return nil
	})
	if err != nil {
		return err
	}
	for _, r := range recs {
		attach(r, groups[r.ID])
	}
	return nil
}

func loadRefs(ctx context.Context, c store.Conn, recs []*Record) error {
	return loadRelated(ctx, c, recs, `
        SELECT memory_id, ref_type, ref_value, anchor_hash
          FROM memory_refs WHERE memory_id IN (%s)
         ORDER BY memory_id, ref_type, ref_value`,
		func(rows *sql.Rows) (string, Ref, error) {
			var id string
			var r Ref
			err := rows.Scan(&id, &r.Type, &r.Value, &r.AnchorHash)
			return id, r, err
		},
		func(r *Record, refs []Ref) { r.Refs = refs })
}

func loadVotes(ctx context.Context, c store.Conn, recs []*Record) error {
	return loadRelated(ctx, c, recs, `
        SELECT memory_id, session_id, verdict, reason, at
          FROM memory_votes WHERE memory_id IN (%s)
         ORDER BY memory_id, session_id`,
		func(rows *sql.Rows) (string, SessionVote, error) {
			var id string
			var v SessionVote
			err := rows.Scan(&id, &v.SessionID, &v.Verdict, &v.Reason, &v.At)
			return id, v, err
		},
		func(r *Record, votes []SessionVote) { r.Votes = votes })
}
