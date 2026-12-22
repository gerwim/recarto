package graph

import (
	"context"
	"database/sql"
	"encoding/json"

	"github.com/gerwim/recarto/internal/store"
)

// A coordinator can connect several operations without repeating the
// topic in its name or path. Only admit production callers with strong
// links to at least two distinct operations. Gather all such candidates
// in one lookup, before ranking and independently of the page size.
func overviewCallers(ctx context.Context, c store.Conn, worktree string, external map[string][]overviewCall, kind, lang string) ([]*overviewNode, error) {
	var ids []string
	for id, sites := range external {
		if len(sites) >= 2 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	var callers []*overviewNode
	err = store.ReadRows(ctx, c, `
SELECT n.id, n.name, n.qualified_name, n.kind, f.language, f.path,
       n.start_line, f.content_hash, n.signature
  FROM json_each(?) j
 CROSS JOIN nodes n ON n.id = j.value AND n.is_test = 0
 CROSS JOIN files f ON f.id = n.file_id AND f.worktree = ?
 ORDER BY f.path, n.start_byte, n.id`, func(rows *sql.Rows) error {
		for rows.Next() {
			var r SearchResult
			if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path,
				&r.Line, &r.fileHash, &r.Signature); err != nil {
				return err
			}
			n := newOverviewNode(r, topicByCall)
			if !n.operation() || kind != "" && r.Kind != kind || lang != "" && r.Language != lang || ValueTier(r) != 0 {
				continue
			}
			n.calls = external[r.NodeID]
			callers = append(callers, n)
		}
		return nil
	}, string(raw), worktree)
	return callers, err
}
