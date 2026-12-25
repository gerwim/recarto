package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

type overload struct {
	target, file, name string
	params             []parse.Parameter
	csharp             bool
	local              bool
}

func (o *overload) formal(i int) string {
	if o.csharp {
		return o.params[i].Overload
	}
	if i >= len(o.params) || len(o.params[i].Types) == 0 {
		return ""
	}
	return o.params[i].Types[0].Name
}

// Only the positions where overloads disagree can affect the decision.
// A position with a common formal can accept e.g. a subtype. A position
// with differing formals needs a known argument and a unique match.
func matchOverload(args []string, group []overload) string {
	if len(group) < 2 {
		return ""
	}
	first := &group[0]
	type difference struct {
		index int
		typ   string
	}
	var differs []difference
	for _, candidate := range group {
		if candidate.name != first.name || candidate.file != first.file {
			return ""
		}
		if candidate.csharp && !fixedCSharpParameters(candidate.params, len(args)) {
			return ""
		}
	}
	for i, arg := range args {
		common := first.formal(i)
		for _, candidate := range group[1:] {
			if candidate.formal(i) != common {
				if arg == "" || first.csharp && strings.HasPrefix(arg, "@") && !first.local {
					return ""
				}
				if !first.csharp {
					arg = javaArrayFormal(arg, i, len(args), group)
				}
				differs = append(differs, difference{i, arg})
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
		for _, d := range differs {
			if candidate.formal(d.index) != d.typ {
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

// A reference array (including int[][]) can be passed as Object[],
// never as a one-dimensional primitive array. Keep exact matching for
// any other competition, including other reference types and varargs
// that would need expansion.
func javaArrayFormal(arg string, i, count int, group []overload) string {
	primitive := func(typ string) bool {
		switch typ {
		case "boolean[]", "byte[]", "char[]", "short[]", "int[]", "long[]", "float[]", "double[]":
			return true
		}
		return false
	}
	if !strings.HasSuffix(arg, "[]") || primitive(arg) {
		return arg
	}
	for _, candidate := range group {
		typ := candidate.formal(i)
		if len(candidate.params) != count || typ != "Object[]" && !primitive(typ) {
			return arg
		}
	}
	return "Object[]"
}

// An omitted optional parameter, params array, by-reference or generic
// parameter can change applicability. Never use partial evidence to
// remove such an overload from a tie.
func fixedCSharpParameters(params []parse.Parameter, count int) bool {
	if len(params) != count {
		return false
	}
	for _, p := range params {
		if p.Overload == "" {
			return false
		}
	}
	return true
}

type overloadChoice struct {
	edge, target string
	conf         float64
}

// A group contains just the highest-confidence candidates for one call.
// Cache parameter lists for the duration of this resolution pass only.
func overloadChoices(ctx context.Context, c store.Conn, wt, table, source string) ([]overloadChoice, error) {
	var choices []overloadChoice
	var group []overload
	var args []string
	var current overloadChoice
	cache := make(map[string][]parse.Parameter)
	finish := func() {
		if id := matchOverload(args, group); id != "" {
			current.target = id
			choices = append(choices, current)
		}
	}
	err := scan(ctx, c, `
SELECT a.edge_id,a.types,c.confidence,c.dst_node_id,n.file_id,n.qualified_name,n.parameters,
       f.language='csharp', c.method='self' AND n.file_id=e.file_id
 FROM `+source+`
 CROSS JOIN edges e ON e.id=a.edge_id
 CROSS JOIN files f ON f.id=e.file_id
 CROSS JOIN `+table+` c ON c.edge_id=a.edge_id
 CROSS JOIN nodes n ON n.id=c.dst_node_id
 WHERE f.worktree=? AND f.language IN ('java','csharp')
   AND EXISTS(SELECT 1 FROM `+table+` x WHERE x.edge_id=a.edge_id LIMIT 1 OFFSET 1)
   AND (c.confidence>=0.9 OR (c.confidence=0.2 AND f.language='java'))
   AND NOT EXISTS(SELECT 1 FROM `+table+` x WHERE x.edge_id=c.edge_id AND x.confidence>c.confidence)
 ORDER BY a.edge_id`, func(rows *sql.Rows) error {
		var edge string
		var types, raw sql.RawBytes
		var conf float64
		var candidate overload
		if err := rows.Scan(&edge, &types, &conf, &candidate.target, &candidate.file, &candidate.name, &raw,
			&candidate.csharp, &candidate.local); err != nil {
			return err
		}
		if edge != current.edge {
			finish()
			current = overloadChoice{edge: edge, conf: conf}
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
func preferOverloads(ctx context.Context, c store.Conn, wt string, m *resolveMaps) error {
	// Keep the v67 table name for upgrade and rollback compatibility.
	// Both languages store a positional array of type names per call.
	table, source := "edge_candidates", "java_arguments a"
	if m == nil {
		table, source = "_cand", "_resolve_scope rs CROSS JOIN java_arguments a ON a.edge_id=rs.edge_id"
	}
	choices, err := overloadChoices(ctx, c, wt, table, source)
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
