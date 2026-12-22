package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

var constructorStrategies = []string{
	stratNameFallback,
	stratImplicitCtor,
}

// A signature change puts the parent call in _resolve_scope, even if its
// argument count and destination are unchanged. Drive the incremental pass
// from that scope so edits don't revisit every call in a large worktree.
const (
	allArguments      = `call_arguments a`
	affectedArguments = `_resolve_scope rs CROSS JOIN call_arguments a ON a.parent_id=rs.edge_id`
)

// Infer the type of new() in an argument only after its enclosing call
// has a unique, well-supported target. Unresolved parents must participate
// too: an edit may have removed the declaration that justified a prior link.
func argumentSites(driver string) string {
	return `
SELECT child.id,child.dst_name,child.dst_recv,child.rooted,a.position,a.name,a.elements,
       coalesce(n.variadic,0),
       CASE WHEN (win.confidence >= 0.9 OR p.syntax='new') AND ` + uniqueWinner + `
            THEN coalesce(n.parameters,'') ELSE '' END
  FROM ` + driver + `
  CROSS JOIN edges child ON child.id=a.edge_id
  CROSS JOIN files f ON f.id=child.file_id
  CROSS JOIN edges p ON p.id=a.parent_id AND p.file_id=child.file_id
  LEFT JOIN edge_candidates win ON win.edge_id=p.id AND win.dst_node_id=p.dst_node_id
  LEFT JOIN nodes n ON n.id=win.dst_node_id
 WHERE f.worktree=?`
}

type argumentTarget struct {
	id, name, recv string
	rooted         bool
}

func (a *argumentTarget) infer(raw string, variadic bool, position int, name string, elements int) error {
	if raw == "" {
		return nil
	}
	var params []parse.Parameter
	if err := json.Unmarshal([]byte(raw), &params); err != nil {
		return fmt.Errorf("decode parameters for call argument %s: %w", a.id, err)
	}
	if name != "" {
		position = -1
		for i, p := range params {
			if p.Name == name {
				position = i
				break
			}
		}
	}
	// params may refer to a single collection or to separate elements.
	// Avoid assuming either form when both are possible.
	if position < 0 || position >= len(params) || variadic && position == len(params)-1 {
		return nil
	}
	types := params[position].Types
	if elements < 0 || elements >= len(types) {
		return nil
	}
	target := types[elements]
	a.name, a.rooted = target.Name, target.Rooted
	if dot := strings.LastIndexByte(a.name, '.'); dot >= 0 {
		a.recv, a.name = a.name[:dot], a.name[dot+1:]
	}
	return nil
}

func resolveArgumentTargets(ctx context.Context, c store.Conn, worktree, driver string) error {
	var changes []argumentTarget
	err := scan(ctx, c, argumentSites(driver), func(rows *sql.Rows) error {
		var old, next argumentTarget
		var position, elements int
		var name, raw string
		var variadic bool
		if err := rows.Scan(&old.id, &old.name, &old.recv, &old.rooted, &position, &name, &elements, &variadic, &raw); err != nil {
			return err
		}
		next.id = old.id
		if err := next.infer(raw, variadic, position, name, elements); err != nil {
			return err
		}
		if old != next {
			changes = append(changes, next)
		}
		return nil
	}, worktree)
	if err != nil || len(changes) == 0 {
		return err
	}
	// Reuse constructor resolution on the changed sites only. Include a
	// newly empty name to discard all stale candidates and its winner.
	if _, err := c.ExecContext(ctx, newCallScope); err != nil {
		return err
	}
	stmt, err := c.PrepareContext(ctx, `UPDATE edges SET dst_name=?,dst_recv=?,rooted=? WHERE id=?`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	ids := make([]string, len(changes))
	for i, a := range changes {
		if _, err := stmt.ExecContext(ctx, a.name, a.recv, a.rooted, a.id); err != nil {
			return err
		}
		ids[i] = a.id
	}
	if err := insertValues(ctx, c, `INSERT INTO _resolve_scope(edge_id) VALUES (?)`, ids); err != nil {
		return err
	}
	if err := resolveScopedCalls(ctx, c, worktree, constructorStrategies); err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, dropCallScope)
	return err
}
