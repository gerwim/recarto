package graph

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// Only a unique best target can supply types for other expressions.
// Lower-confidence interface implementations don't compete with the
// declaration on which the call was type checked.
const uniqueWinner = `NOT EXISTS (
    SELECT 1 FROM edge_candidates alt
     WHERE alt.edge_id=p.id AND alt.dst_node_id<>p.dst_node_id
       AND alt.confidence>=win.confidence)`

const (
	allResults      = `call_results r`
	affectedResults = `_resolve_scope rs CROSS JOIN call_results r ON r.producer_id=rs.edge_id`
)

type resultUpdate struct {
	edge, name string
	rooted     bool
}

type resultChanges []resultUpdate

// Keep a left join so a removed or ambiguous declaration also clears
// previously inferred types.
func changedResults(ctx context.Context, c store.Conn, worktree, source string) (resultChanges, error) {
	var changes resultChanges
	err := scan(ctx, c, `
SELECT r.edge_id,r.type_name,r.rooted,f.language,r.result_index,r.result_count,
       CASE WHEN win.confidence>=0.9 AND `+uniqueWinner+`
                 AND (f.language<>'go' OR win.method IN ('package','typed'))
            THEN CASE WHEN r.awaited THEN n.awaited_type ELSE n.result_type END
            ELSE '' END
  FROM `+source+`
  CROSS JOIN edges p ON p.id=r.producer_id
  CROSS JOIN files f ON f.id=p.file_id
  LEFT JOIN edge_candidates win ON win.edge_id=p.id AND win.dst_node_id=p.dst_node_id
  LEFT JOIN nodes n ON n.id=win.dst_node_id
 WHERE f.worktree=? AND (r.type_name<>'' OR (win.confidence>=0.9 AND n.result_type<>''))`, func(rows *sql.Rows) error {
		var raw, old, language string
		var index, count int
		var root bool
		var change resultUpdate
		if err := rows.Scan(&change.edge, &old, &root, &language, &index, &count, &raw); err != nil {
			return err
		}
		if language == "go" && raw != "" {
			// A signature edit can change the number or order of
			// return types without touching the caller.
			types := strings.Split(raw, ",")
			raw = ""
			if len(types) == count && index >= 0 && index < count {
				raw = types[index]
			}
		}
		change.name, change.rooted = strings.CutPrefix(raw, "global::")
		if change.name != old || change.rooted != root {
			changes = append(changes, change)
		}
		return nil
	}, worktree)
	return changes, err
}

func (changes resultChanges) apply(ctx context.Context, c store.Conn) error {
	if _, err := c.ExecContext(ctx, newCallScope); err != nil {
		return err
	}
	update, err := c.PrepareContext(ctx, `UPDATE call_results SET type_name=?,rooted=? WHERE edge_id=?`)
	if err != nil {
		return err
	}
	defer func() { _ = update.Close() }()
	edges := make([]string, len(changes))
	for i, t := range changes {
		edges[i] = t.edge
		if _, err := update.ExecContext(ctx, t.name, t.rooted, t.edge); err != nil {
			return err
		}
	}
	return insertValues(ctx, c, `INSERT INTO _resolve_scope(edge_id) VALUES (?)`, edges)
}

// Each pass only revisits consumers of a changed result. Resolve their
// dependent constructor arguments before replacing the current scope.
// Forward-only dependencies are capped when the file graph is built.
func resolveDependentCalls(ctx context.Context, c store.Conn, worktree string, full bool) error {
	results, arguments := affectedResults, affectedArguments
	if full {
		results, arguments = allResults, allArguments
	}
	for depth := 0; ; depth++ {
		changes, err := changedResults(ctx, c, worktree, results)
		if err != nil {
			return err
		}
		if err := resolveArgumentTargets(ctx, c, worktree, arguments); err != nil {
			return err
		}
		if len(changes) == 0 {
			if depth > 0 && full {
				_, err = c.ExecContext(ctx, dropCallScope)
			}
			return err
		}
		if depth >= maxResultDepth {
			return errors.New("invalid call result dependency depth")
		}
		if err := changes.apply(ctx, c); err != nil {
			return err
		}
		if err := resolveChangedCalls(ctx, c, worktree); err != nil {
			return err
		}
		results, arguments = affectedResults, affectedArguments
	}
}
