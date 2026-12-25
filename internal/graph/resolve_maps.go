package graph

import (
	"context"
	"database/sql"

	"github.com/gerwim/recarto/internal/store"
)

type fileInfo struct{ id, path, lang string }
type fileName struct{ file, name string }

type memberKey struct{ parent, name string }

// One record per declaration. The secondary indexes share these pointers.
type resolveNode struct {
	private                     bool
	id, fileID, qn              string
	kind, dispatch              string
	parentID                    string
	start, localStart, localEnd int64
	callParameters
}

// A full resolve needs each call for receiver lookup, name fallback and
// target selection. Keep the previous target until the last pass so an
// unchanged winner never causes a write to either edges or idx_edges_dst.
type callSite struct {
	argCount                int
	id, fileID              string
	start                   int64
	dstName, dstRecv        string
	rowID                   int64
	previous                string
	syntax                  string
	bound, rooted, imported bool
	noGuess                 bool
	source                  *resolveNode
	winner                  *denormWinner
}

// Only the worktree being resolved participates. calls preserves scan order
// for the write-back pass. edges indexes the same records for SQL RETURNING.
type resolveMaps struct {
	files        map[string]fileInfo
	nodes        map[string]*resolveNode
	edges        map[string]*callSite
	calls        []*callSite
	callable     map[string][]*resolveNode
	types        map[string][]*resolveNode
	members      map[memberKey][]*resolveNode
	locals       map[fileName][]*resolveNode
	pyClasses    map[fileName]bool
	privateNames map[string]bool
}

func buildResolveMaps(ctx context.Context, c store.Conn, worktree string) (*resolveMaps, error) {
	m := &resolveMaps{
		files:        make(map[string]fileInfo),
		nodes:        make(map[string]*resolveNode),
		edges:        make(map[string]*callSite),
		callable:     make(map[string][]*resolveNode),
		types:        make(map[string][]*resolveNode),
		members:      make(map[memberKey][]*resolveNode),
		locals:       make(map[fileName][]*resolveNode),
		pyClasses:    make(map[fileName]bool),
		privateNames: make(map[string]bool),
	}
	if err := scan(ctx, c, `SELECT id, path, language FROM files WHERE worktree = ?`, func(rows *sql.Rows) error {
		var f fileInfo
		if err := rows.Scan(&f.id, &f.path, &f.lang); err != nil {
			return err
		}
		m.files[f.id] = f
		return nil
	}, worktree); err != nil {
		return nil, err
	}
	if err := scan(ctx, c, `
SELECT n.id, n.file_id, n.start_byte, n.name, n.kind, n.dispatch,
       n.local_start_byte, n.local_end_byte, n.min_args, n.param_count,n.variadic, n.is_private, n.qualified_name,
       coalesce((SELECT pc.src_node_id FROM edges pc
                  WHERE pc.dst_node_id=n.id AND pc.kind='contains'), '')
  FROM nodes n JOIN files f ON f.id = n.file_id
 WHERE f.worktree = ?`, func(rows *sql.Rows) error {
		n := new(resolveNode)
		var name string
		if err := rows.Scan(&n.id, &n.fileID, &n.start, &name, &n.kind, &n.dispatch,
			&n.localStart, &n.localEnd, &n.minArgs, &n.paramCount, &n.variadic, &n.private, &n.qn, &n.parentID); err != nil {
			return err
		}
		m.indexNode(name, n)
		return nil
	}, worktree); err != nil {
		return nil, err
	}
	var sourceID string
	if err := scan(ctx, c, `
SELECT ed.id, ed.rowid, ed.file_id, ed.start_byte, ed.dst_name,
       ed.dst_recv, ed.syntax, ed.rooted, ed.arg_count, coalesce(ed.dst_node_id,''),
       CASE WHEN ed.dst_recv IN ('','this') OR f.language='csharp' THEN coalesce(ed.src_node_id,'') ELSE '' END
  FROM edges ed JOIN files f ON f.id = ed.file_id
 WHERE f.worktree = ? AND ed.kind = 'calls'`, func(rows *sql.Rows) error {
		e := new(callSite)
		if err := rows.Scan(&e.id, &e.rowID, &e.fileID, &e.start, &e.dstName, &e.dstRecv, &e.syntax, &e.rooted, &e.argCount, &e.previous, &sourceID); err != nil {
			return err
		}
		// Share one copy of each file id across all its calls.
		e.fileID = m.files[e.fileID].id
		if sourceID != "" {
			e.source = m.nodes[sourceID]
		}
		m.calls = append(m.calls, e)
		m.edges[e.id] = e
		return nil
	}, worktree); err != nil {
		return nil, err
	}
	return m, nil
}

func (m *resolveMaps) indexNode(name string, n *resolveNode) {
	file := m.files[n.fileID]
	n.fileID = file.id
	m.nodes[n.id] = n
	if n.localEnd > 0 {
		key := fileName{file.id, name}
		m.locals[key] = append(m.locals[key], n)
		return
	}
	switch n.kind {
	case "method", "constructor", "function":
		m.callable[name] = append(m.callable[name], n)
		if n.private {
			m.privateNames[name] = true
		}
	case "class", "record", "struct":
		m.types[name] = append(m.types[name], n)
		if file.lang == "python" && n.kind == "class" {
			m.pyClasses[fileName{file.id, name}] = true
		}
	}
	switch n.kind {
	case "method", "property", "function", "constructor":
		// A method and a property can have exactly the same qualified
		// name. A Kotlin property alone is no proof of a callable.
		if file.lang == "php" && n.kind != "method" || file.lang == "kotlin" && n.kind == "property" {
			return
		}
		key := memberKey{parentSegment(n.qn), name}
		m.members[key] = append(m.members[key], n)
	}
}

// rowid is local to this transaction. No strategy inserts or removes edges.
// Update changed rows by their table key, including old targets that no
// longer have a candidate. The single write transaction publishes every
// changed target together with its candidates.
func applyWinners(ctx context.Context, c store.Conn, calls []*callSite) error {
	stmt, err := c.PrepareContext(ctx, `UPDATE edges SET dst_node_id = ? WHERE rowid = ?`)
	if err != nil {
		return err
	}
	for _, e := range calls {
		var target any
		if e.winner != nil {
			if e.previous == e.winner.dstID {
				continue
			}
			target = e.winner.dstID
		} else if e.previous == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, target, e.rowID); err != nil {
			_ = stmt.Close()
			return err
		}
	}
	return stmt.Close()
}
