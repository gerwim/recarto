package graph

import (
	"context"
	"database/sql"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

const fallbackLimit = 10

// nearestTargets applies the two caller-specific preferences from
// betterCandidate to the sorted list for one spelling and call form.
// Paths uniquely identify files within the worktree being resolved.
func nearestTargets(matches []denormWinner, caller string, window *[fallbackLimit]denormWinner) []denormWinner {
	near := window[:0]
	dir := topDir(caller)
	for tier := 0; tier < 3; tier++ {
		for _, candidate := range matches {
			candidate.sameFile = candidate.path == caller
			candidate.sameDir = topDir(candidate.path) == dir
			priority := 2
			if candidate.sameFile {
				priority = 0
			} else if candidate.sameDir {
				priority = 1
			}
			if priority != tier {
				continue
			}
			near = append(near, candidate)
			if len(near) == min(fallbackLimit, len(matches)) {
				return near
			}
		}
	}
	return near
}

// One execution writes all targets of a call. Ambiguity was determined
// before the cap, so the edge and confidence are shared by every row.
type fallbackWriter struct {
	inserts [fallbackLimit + 1]*sql.Stmt
	args    [fallbackLimit + 2]any
}

func (w *fallbackWriter) insert(ctx context.Context, c store.Conn, edge string, targets []denormWinner) error {
	n := len(targets)
	stmt := w.inserts[n]
	if stmt == nil {
		query := `WITH targets(id) AS (VALUES ` + strings.Repeat("(?),", n-1) + `(?))
		    INSERT OR IGNORE INTO edge_candidates(edge_id, dst_node_id, confidence, method)
		    SELECT ?, id, ?, 'name' FROM targets`
		var err error
		stmt, err = c.PrepareContext(ctx, query)
		if err != nil {
			return err
		}
		w.inserts[n] = stmt
	}
	for i := range targets {
		w.args[i] = targets[i].dstID
	}
	w.args[n], w.args[n+1] = edge, targets[0].conf
	_, err := stmt.ExecContext(ctx, w.args[:n+2]...)
	return err
}

func (w *fallbackWriter) close() {
	for _, stmt := range w.inserts {
		if stmt != nil {
			_ = stmt.Close()
		}
	}
}
