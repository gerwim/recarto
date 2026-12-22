package syncserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"log"
	"net/http"
	"strconv"

	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

// defaultChangesLimit / maxChangesLimit bound one GET /changes page.
const (
	defaultChangesLimit = 500
	maxChangesLimit     = 2000
)

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, code int, msg string) {
	http.Error(w, msg, code)
}

// handleGetChanges answers GET /v1/repos/{key}/changes?since=&limit=: records
// with sync_index.seq > since, oldest-first, up to limit (+1 to detect `more`
// without a second query).
func (s *Server) handleGetChanges(w http.ResponseWriter, r *http.Request) {
	rs, err := s.storeFor(r.PathValue("key"))
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	since, _ := strconv.ParseInt(r.URL.Query().Get("since"), 10, 64)
	limit := defaultChangesLimit
	if v := r.URL.Query().Get("limit"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			limit = n
		}
	}
	if limit > maxChangesLimit {
		limit = maxChangesLimit
	}

	page, err := rs.readChanges(r.Context(), since, limit)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("sync: pull %s since=%d → %d records (cursor=%d more=%v)",
		r.PathValue("key"), since, len(page.Records), page.Cursor, page.More)
	writeJSON(w, page)
}

type changeEntry struct {
	id      string
	seq     int64
	deleted bool
	at      int64
}

// Read the cursor and the memories it describes from a single snapshot.
// A concurrent push is either in this page or available on a later pull.
func (rs *repoStore) readChanges(ctx context.Context, since int64, limit int) (syncwire.ChangesResponse, error) {
	var page syncwire.ChangesResponse
	err := rs.st.ReadTx(ctx, func(c store.Conn) error {
		var entries []changeEntry
		var ids []string
		page = syncwire.ChangesResponse{Cursor: since}
		err := store.ReadRows(ctx, c, `SELECT memory_id, seq, deleted, updated_at FROM sync_index
      WHERE seq > ? ORDER BY seq LIMIT ?`, func(rows *sql.Rows) error {
			for rows.Next() {
				if len(entries) == limit {
					page.More = true
					break
				}
				var ent changeEntry
				if err := rows.Scan(&ent.id, &ent.seq, &ent.deleted, &ent.at); err != nil {
					return err
				}
				entries = append(entries, ent)
				if !ent.deleted {
					ids = append(ids, ent.id)
				}
			}
			return nil
		}, since, limit+1)
		if err != nil {
			return err
		}
		records, err := memory.ReadSyncRecords(ctx, c, ids)
		if err != nil {
			return err
		}
		page.Records = make([]syncwire.Record, 0, len(entries))
		for _, ent := range entries {
			page.Cursor = ent.seq
			if ent.deleted {
				page.Records = append(page.Records, syncwire.Record{ID: ent.id, Deleted: true, UpdatedAt: ent.at})
			} else if rec, ok := records[ent.id]; ok {
				// A row purged by older maintenance may have no tombstone. Advance
				// past it so it cannot block subsequent changes.
				page.Records = append(page.Records, rec)
			}
		}
		return nil
	})
	return page, err
}

// applyPage commits all accepted records with their change index. An
// identical replay has no effect on the cursor. WriteTx can retry, so
// counters are local to each attempt.
func (rs *repoStore) applyPage(ctx context.Context, recs []syncwire.Record) (syncwire.PushResponse, error) {
	var result syncwire.PushResponse
	err := rs.st.WriteTx(ctx, func(c store.Conn) error {
		result = syncwire.PushResponse{}
		for _, rec := range recs {
			outcome, id, err := rs.eng.SyncApplyTx(ctx, c, rec)
			if err != nil {
				return err
			}
			if outcome == memory.SyncNoop {
				continue
			}
			at := rec.UpdatedAt
			if !rec.Deleted {
				// A reinforcement or a newer local edit can change the winning clock.
				if err := c.QueryRowContext(ctx, `SELECT updated_at FROM memories WHERE id=?`, id).Scan(&at); err != nil {
					return err
				}
			}
			result.Cursor, err = bumpSyncIndexTx(ctx, c, id, rec.Deleted, at)
			if err != nil {
				return err
			}
			result.Accepted++
		}
		if result.Accepted == 0 {
			return c.QueryRowContext(ctx, `SELECT COALESCE(MAX(value),0) FROM counters WHERE scope='sync' AND metric='seq'`).Scan(&result.Cursor)
		}
		return nil
	})
	if err != nil {
		return syncwire.PushResponse{}, err
	}
	return result, nil
}

func (s *Server) handlePostChanges(w http.ResponseWriter, r *http.Request) {
	var req syncwire.PushRequest
	if !readRequest(w, r, maxPushBytes, maxDecompressedBytes, &req) {
		return
	}
	for _, rec := range req.Records {
		if err := memory.ValidateSyncRecord(rec); err != nil {
			httpError(w, http.StatusBadRequest, err.Error())
			return
		}
	}
	rs, err := s.storeFor(r.PathValue("key"))
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	result, err := rs.applyPage(r.Context(), req.Records)
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	log.Printf("sync: push %s %d records, %d accepted (cursor=%d)", r.PathValue("key"), len(req.Records), result.Accepted, result.Cursor)
	writeJSON(w, result)
}
