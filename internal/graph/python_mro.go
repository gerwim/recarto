package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"regexp"
	"slices"

	"github.com/gerwim/recarto/internal/store"
)

// Each class ID maps to its bases in source order. The empty ID is an
// unresolved base. Never skip it to give a later base precedence.
type pythonBases map[string][]string

// The parser emits extends edges for named bases. A call, starred
// argument or metaclass in the same header can change the lookup order
// without contributing another edge. Only narrow a complete, plain
// header. Also leave truncated signatures and parametrized bases alone.
var plainPythonClass = regexp.MustCompile(`^class\s+[\pL\pN_]+\s*(\([\pL\pN_.,\s]*\))?\s*:`)

// Python uses C3 linearization. Merge each parent's order with the list
// of direct bases. The first head absent from every tail is next. If
// the lists disagree, the class has no consistent resolution order.
func mergePythonBases(order []string, lists [][]string) []string {
	for {
		done := true
		head := ""
		for _, list := range lists {
			if len(list) == 0 {
				continue
			}
			done = false
			if !slices.ContainsFunc(lists, func(other []string) bool {
				return len(other) > 1 && slices.Contains(other[1:], list[0])
			}) {
				head = list[0]
				break
			}
		}
		if done {
			return order
		}
		if head == "" {
			return nil
		}
		order = append(order, head)
		for i, list := range lists {
			if len(list) != 0 && list[0] == head {
				lists[i] = list[1:]
			}
		}
	}
}

// Use the same eight-generation bound as inheritedReceivers. Bound
// breadth as well. For incomplete, cyclic or unusually large graphs
// keep the ordinary nearest-declaration candidates.
func (bases pythonBases) order(root string) []string {
	// Single inheritance already follows distance. Check for a fork
	// before allocating a memo for the ancestry of one receiver.
	id := root
	for depth := 0; depth < 8 && len(bases[id]) == 1; depth++ {
		id = bases[id][0]
	}
	if len(bases[id]) < 2 {
		return nil
	}
	const maxClasses = 64
	type entry struct {
		order  []string
		height int
	}
	memo := make(map[string]entry)
	var visit func(string, int) []string
	visit = func(id string, depth int) []string {
		if id == "" || depth > 8 {
			return nil
		}
		if previous, ok := memo[id]; ok {
			if depth+previous.height > 8 {
				return nil
			}
			return previous.order
		}
		parents, ok := bases[id]
		if !ok || len(memo) >= maxClasses || len(parents) >= maxClasses {
			return nil
		}
		memo[id] = entry{} // a repeated visit before completion is a cycle
		lists := make([][]string, 0, len(parents)+1)
		height := 0
		for _, parent := range parents {
			order := visit(parent, depth+1)
			if order == nil {
				return nil
			}
			lists = append(lists, order)
			height = max(height, memo[parent].height+1)
		}
		order := mergePythonBases([]string{id}, append(lists, parents))
		memo[id] = entry{order, height}
		return order
	}
	return visit(root, 0)
}

// Only populate overrides for Python classes affected by multiple
// inheritance. The table lives as long as the receiver snapshot.
func pythonMethodOrder(ctx context.Context, c store.Conn, worktree string) error {
	bases := pythonBases{}
	err := scan(ctx, c, `
SELECT n.id,n.signature,e.id IS NOT NULL,coalesce(e.dst_node_id,'')
 FROM files f CROSS JOIN nodes n ON n.file_id=f.id AND n.kind='class'
 LEFT JOIN edges e ON e.src_node_id=n.id AND e.kind='extends'
 WHERE f.worktree=? AND f.language='python'
 ORDER BY n.id, e.start_byte`, func(rows *sql.Rows) error {
		var class, signature, parent string
		var extends bool
		if err := rows.Scan(&class, &signature, &extends, &parent); err != nil {
			return err
		}
		if !plainPythonClass.MatchString(signature) {
			return nil
		}
		if extends {
			bases[class] = append(bases[class], parent)
		} else {
			bases[class] = nil
		}
		return nil
	}, worktree)
	if err != nil {
		return err
	}
	orders := make(map[string][]string)
	for id := range bases {
		if err := ctx.Err(); err != nil {
			return err
		}
		if order := bases.order(id); order != nil {
			orders[id] = order[1:]
		}
	}
	if len(orders) == 0 {
		return nil
	}
	data, err := json.Marshal(orders)
	if err != nil {
		return err
	}
	_, err = c.ExecContext(ctx, `
INSERT INTO python_mro(root_id, node_id, position)
 SELECT r.key, n.value, n.key+1 FROM json_each(?) r CROSS JOIN json_each(r.value) n`, string(data))
	return err
}

// A different lookup order can only affect a call if two ancestors
// provide a method with that name. Start at those definitions to include
// typed callers in other files without revisiting every Python call.
func scopePythonOrder(ctx context.Context, c store.Conn, worktree string) error {
	if err := pythonMethodOrder(ctx, c, worktree); err != nil {
		return err
	}
	_, err := c.ExecContext(ctx, `
INSERT OR IGNORE INTO _resolve_scope(edge_id)
WITH methods AS MATERIALIZED (
  SELECT p.root_id, p.node_id, n.id, n.name
   FROM python_mro p
   CROSS JOIN edges e ON e.src_node_id=p.node_id AND e.kind='contains'
   CROSS JOIN nodes n ON n.id=e.dst_node_id AND n.kind='method'
), conflicts AS (
  SELECT root_id,name FROM methods GROUP BY root_id,name HAVING count(DISTINCT node_id)>1
)
SELECT ec.edge_id FROM conflicts c JOIN methods m USING (root_id,name)
  CROSS JOIN edge_candidates ec ON ec.dst_node_id=m.id AND ec.method='typed'
  CROSS JOIN edges e ON e.id=ec.edge_id
  CROSS JOIN files f ON f.id=e.file_id
 WHERE f.worktree=? AND f.language='python'`, worktree)
	return err
}
