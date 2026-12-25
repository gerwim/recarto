package graph

import (
	"context"
	"slices"
	"strings"
)

// Only attribute the matches on this page. The hash is from the exact
// bytes searched. A changed or unindexed file still has useful text and
// line numbers but no trustworthy indexed symbol.
func (e *Engine) attributeContent(ctx context.Context, worktree string, page []contentHit) error {
	for batch := range slices.Chunk(page, 128) {
		if err := e.attributeBatch(ctx, worktree, batch); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) attributeBatch(ctx context.Context, worktree string, batch []contentHit) error {
	args := make([]any, 0, len(batch)*4+1)
	for i, hit := range batch {
		args = append(args, i, hit.Path, hit.hash, hit.offset)
	}
	args = append(args, worktree)
	values := strings.TrimSuffix(strings.Repeat("(?,?,?,?),", len(batch)), ",")
	rows, err := e.st.DB.QueryContext(ctx, `
WITH hits(idx,path,hash,pos) AS (VALUES `+values+`)
SELECT h.idx,n.qualified_name,n.kind,n.is_test
  FROM hits h
  JOIN files f ON f.worktree=? AND f.path=h.path AND f.content_hash=h.hash
  JOIN nodes n ON n.file_id=f.id
 WHERE n.start_byte<=h.pos AND n.end_byte>h.pos
 ORDER BY h.idx,n.end_byte-n.start_byte,n.qualified_name,n.kind`, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	// The shortest enclosing range is the innermost definition.
	last := -1
	for rows.Next() {
		var i int
		var name, kind string
		var isTest bool
		if err := rows.Scan(&i, &name, &kind, &isTest); err != nil {
			return err
		}
		if i != last {
			batch[i].Symbol = name
			batch[i].Kind = kind
			batch[i].isTest = isTest
			last = i
		}
	}
	return rows.Err()
}
