package graph

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

type javaOverload struct {
	target, file, name string
	params             []parse.Parameter
}

func (o *javaOverload) formal(i int) string {
	if i >= len(o.params) || len(o.params[i].Types) == 0 {
		return ""
	}
	return o.params[i].Types[0].Name
}

// Only the positions where overloads disagree can affect the decision.
// A position with a common formal can accept e.g. a subtype. A position
// with differing formals needs a known argument and an exact match.
func javaMatch(args []string, group []javaOverload) string {
	if len(group) < 2 {
		return ""
	}
	first := &group[0]
	var differs []int
	for _, candidate := range group {
		if candidate.name != first.name || candidate.file != first.file {
			return ""
		}
	}
	for i, arg := range args {
		common := first.formal(i)
		for _, candidate := range group[1:] {
			if candidate.formal(i) != common {
				if arg == "" {
					return ""
				}
				differs = append(differs, i)
				break
			}
		}
	}
	var target string
next:
	for _, candidate := range group {
		// An expanded varargs tail cannot be an exact fixed-arity match.
		if len(candidate.params) != len(args) {
			continue
		}
		for _, i := range differs {
			if candidate.formal(i) != args[i] {
				continue next
			}
		}
		if target != "" {
			return ""
		}
		target = candidate.target
	}
	return target
}

type javaChoice struct {
	edge, target string
	conf         float64
}

// A group contains just the highest-confidence candidates for one call.
// Cache parameter lists for the duration of this resolution pass only.
func javaChoices(ctx context.Context, c store.Conn, wt, table, source string) ([]javaChoice, error) {
	var choices []javaChoice
	var group []javaOverload
	var args []string
	var current javaChoice
	cache := make(map[string][]parse.Parameter)
	finish := func() {
		if id := javaMatch(args, group); id != "" {
			current.target = id
			choices = append(choices, current)
		}
	}
	err := scan(ctx, c, `
SELECT a.edge_id,a.types,c.confidence,c.dst_node_id,n.file_id,n.qualified_name,n.parameters
 FROM `+source+`
 CROSS JOIN edges e ON e.id=a.edge_id
 CROSS JOIN files f ON f.id=e.file_id
 CROSS JOIN `+table+` c ON c.edge_id=a.edge_id
 CROSS JOIN nodes n ON n.id=c.dst_node_id
 WHERE f.worktree=? AND f.language='java'
   AND EXISTS(SELECT 1 FROM `+table+` x WHERE x.edge_id=a.edge_id LIMIT 1 OFFSET 1)
   AND (c.confidence>=0.9 OR c.confidence=0.2)
   AND NOT EXISTS(SELECT 1 FROM `+table+` x WHERE x.edge_id=c.edge_id AND x.confidence>c.confidence)
 ORDER BY a.edge_id`, func(rows *sql.Rows) error {
		var edge string
		var types, raw sql.RawBytes
		var conf float64
		var candidate javaOverload
		if err := rows.Scan(&edge, &types, &conf, &candidate.target, &candidate.file, &candidate.name, &raw); err != nil {
			return err
		}
		if edge != current.edge {
			finish()
			current = javaChoice{edge: edge, conf: conf}
			group = group[:0]
			if err := json.Unmarshal(types, &args); err != nil {
				return err
			}
		}
		candidate.params = cache[candidate.target]
		if candidate.params == nil && len(raw) > 0 {
			if err := json.Unmarshal(raw, &candidate.params); err != nil {
				return err
			}
			cache[candidate.target] = candidate.params
		}
		group = append(group, candidate)
		return nil
	}, wt)
	if err != nil {
		return nil, err
	}
	finish()
	return choices, nil
}

// A tied alternative can still apply via widening or boxing. Retain the
// candidate at lower confidence. The full pass keeps its winner in memory
// until applyWinners, while the incremental pass uses scopedBest.
func preferJavaOverloads(ctx context.Context, c store.Conn, wt string, m *resolveMaps) error {
	table, source := "edge_candidates", "java_arguments a"
	if m == nil {
		table, source = "_cand", "_resolve_scope rs CROSS JOIN java_arguments a ON a.edge_id=rs.edge_id"
	}
	choices, err := javaChoices(ctx, c, wt, table, source)
	if err != nil || len(choices) == 0 {
		return err
	}
	stmt, err := c.PrepareContext(ctx, `UPDATE `+table+` SET confidence=CASE WHEN confidence=0.2 THEN 0.1 ELSE 0.6 END
   WHERE edge_id=? AND dst_node_id<>? AND confidence=?`)
	if err != nil {
		return err
	}
	defer func() { _ = stmt.Close() }()
	for _, r := range choices {
		if _, err := stmt.ExecContext(ctx, r.edge, r.target, r.conf); err != nil {
			return err
		}
		if m != nil {
			e := m.edges[r.edge]
			winner := m.candidate(e, r.target, r.conf)
			e.winner = &winner
		}
	}
	return nil
}
