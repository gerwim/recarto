package memory

import (
	"context"
	"database/sql"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// queryIn runs a read in bounded batches. The one %s in the SQL template
// expands to placeholders. All values, including any leading parameters,
// are bound. Close each reader before starting the next batch.
func (e *Engine) queryIn(ctx context.Context, query string, values []string,
	read func(*sql.Rows) error, leading ...any) error {
	for chunk := range slices.Chunk(values, 500) {
		args := make([]any, len(leading), len(leading)+len(chunk))
		copy(args, leading)
		for _, v := range chunk {
			args = append(args, v)
		}
		stmt := fmt.Sprintf(query, strings.Repeat("?,", len(chunk)-1)+"?")
		rows, err := e.st.DB.QueryContext(ctx, stmt, args...)
		if err != nil {
			return err
		}
		err = read(rows)
		closeErr := rows.Close()
		if err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

func (e *Engine) loadByIDs(ctx context.Context, idset map[string]bool) ([]*Record, error) {
	var recs []*Record
	ids := slices.Sorted(maps.Keys(idset))
	err := e.queryIn(ctx, selectMemoriesSQL+` WHERE id IN (%s) ORDER BY id`, ids, func(rows *sql.Rows) error {
		part, err := scanMemories(rows)
		if err != nil {
			return err
		}
		recs = append(recs, part...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if err := e.loadRefs(ctx, recs); err != nil {
		return nil, err
	}
	return recs, nil
}

// loadRelated reads the children of a set of memories in index order.
// Keeping refs and votes separate avoids multiplying rows on a join.
func loadRelated[T any](ctx context.Context, e *Engine, recs []*Record, query string,
	scan func(*sql.Rows) (string, T, error), attach func(*Record, []T)) error {
	groups := make(map[string][]T, len(recs))
	ids := make([]string, 0, len(recs))
	for _, r := range recs {
		if _, ok := groups[r.ID]; !ok {
			ids = append(ids, r.ID)
			groups[r.ID] = nil
		}
	}
	err := e.queryIn(ctx, query, ids, func(rows *sql.Rows) error {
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

func (e *Engine) loadRefs(ctx context.Context, recs []*Record) error {
	return loadRelated(ctx, e, recs, `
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

func (e *Engine) loadVotes(ctx context.Context, recs []*Record) error {
	return loadRelated(ctx, e, recs, `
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
