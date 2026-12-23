package graph

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/gerwim/recarto/internal/store"
)

// A coordinator can connect several operations without repeating the
// topic in its name or path. Only admit production callers with strong
// links to at least two distinct operations. Bound the lookup independently of
// the page size, keeping the best connected callers on overflow.
func overviewCallers(ctx context.Context, c store.Conn, worktree string, external map[string][]overviewCall, kind, lang string, window int) ([]*overviewNode, error) {
	var ids []string
	for id, sites := range external {
		if len(sites) >= 2 {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > window {
		slices.SortFunc(ids, func(a, b string) int {
			return cmp.Or(cmp.Compare(len(external[b]), len(external[a])), cmp.Compare(a, b))
		})
		ids = ids[:window]
	}
	raw, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	var callers []*overviewNode
	err = store.ReadRows(ctx, c, `
SELECT n.id, n.name, n.qualified_name, n.kind, f.language, f.path,
       n.start_line, f.content_hash, n.signature, n.body_form
  FROM json_each(?) j
 CROSS JOIN nodes n ON n.id = j.value AND n.is_test = 0
 CROSS JOIN files f ON f.id = n.file_id AND f.worktree = ?
 ORDER BY f.path, n.start_byte, n.id`, func(rows *sql.Rows) error {
		for rows.Next() {
			var r SearchResult
			if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path,
				&r.Line, &r.fileHash, &r.Signature, &r.form); err != nil {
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
