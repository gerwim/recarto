package graph

import (
	"context"

	"github.com/gerwim/recarto/internal/store"
)

// GraphQL references occupy distinct namespaces. A field or enum value
// called ID must never become the definition of the scalar ID. Resolve
// each spelling once per namespace, even in a schema with thousands of
// repeated field types. Prefer a unique declaration in this document,
// then this directory, then this worktree. Independent schemas can have
// identical names. Do not invent a link by choosing the first path.
func resolveGraphQL(ctx context.Context, c store.Conn, worktree, scope string, args ...any) error {
	_, err := c.ExecContext(ctx, `
WITH refs AS MATERIALIZED (
  SELECT e.id, e.file_id, e.src_node_id, e.dst_name, e.syntax, rtrim(f.path,replace(f.path,'/','')) AS dir
    FROM (SELECT id, file_id, src_node_id, dst_name, syntax FROM edges
           WHERE kind IN ('references','implements') AND `+scope+`) e
    JOIN files f ON f.id=e.file_id
   WHERE f.language='graphql'
), defs AS MATERIALIZED (
  SELECT i.dst_name, i.syntax, n.id, n.file_id, rtrim(f.path,replace(f.path,'/','')) AS dir
    FROM (SELECT DISTINCT dst_name, syntax FROM refs) i
    CROSS JOIN nodes n ON n.name=i.dst_name
    CROSS JOIN files f ON f.id=n.file_id
   WHERE f.worktree=? AND f.language='graphql'
     AND CASE i.syntax
         WHEN 'type' THEN n.kind IN ('type','interface','enum')
         WHEN 'interface' THEN n.kind='interface'
         WHEN 'directive' THEN n.kind='directive'
         WHEN 'fragment' THEN n.kind='fragment'
         ELSE 0 END
), local AS (
  SELECT dst_name, syntax, file_id, min(id) AS id FROM defs
   GROUP BY dst_name, syntax, file_id HAVING count(*)=1
), nearby AS (
  SELECT dst_name, syntax, dir, min(id) AS id FROM defs
   GROUP BY dst_name, syntax, dir HAVING count(*)=1
), anywhere AS (
  SELECT dst_name, syntax, min(id) AS id FROM defs
   GROUP BY dst_name, syntax HAVING count(*)=1
), targets AS MATERIALIZED (
  SELECT r.id, CASE WHEN r.syntax='interface'
         THEN nullif(coalesce(l.id,n.id,a.id), r.src_node_id)
         ELSE coalesce(l.id,n.id,a.id) END AS target
    FROM refs r
    LEFT JOIN local l USING (dst_name,syntax,file_id)
    LEFT JOIN nearby n USING (dst_name,syntax,dir)
    LEFT JOIN anywhere a USING (dst_name,syntax)
)
UPDATE edges SET dst_node_id=t.target FROM targets t
 WHERE edges.id=t.id AND edges.dst_node_id IS NOT t.target`, append(args, worktree)...)
	return err
}
