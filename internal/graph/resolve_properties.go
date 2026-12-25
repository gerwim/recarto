package graph

import (
	"context"
	"database/sql"

	"github.com/gerwim/recarto/internal/store"
)

// Combine direct results such as Get().Run() with property lookups.
// For x.Value.Run(), find the lexical or inferred type of x, then the declared
// type of Value. Multiple visible declarations have to agree. A known
// external type also matters: it prevents Run from falling back to an
// unrelated instance method in the project.
func derivedReceivers(source, results string) string {
	return `
INSERT INTO recv_types(edge_id,dst_name,ef_language,syntax,type_name,file_id,local_class,rooted,arg_count)
SELECT ed.id,ed.dst_name,ef.language,ed.syntax,min(d.type_name),ed.file_id,0,min(d.rooted),ed.arg_count
  FROM ` + source + `
  CROSS JOIN edges ed ON ed.id=r.edge_id
  CROSS JOIN files ef ON ef.id=ed.file_id
  LEFT JOIN type_bindings tb ON ed.syntax<>'result' AND ` + receiverInScope("r.receiver") + `
  LEFT JOIN call_results cr ON ed.syntax='result' AND cr.edge_id=ed.id
  CROSS JOIN type_bindings d ON d.name=r.member AND d.member_owner<>''
       AND ` + qualifiedNameSQL("d.member_owner", "coalesce(cr.type_name,tb.type_name)", "coalesce(cr.rooted,tb.rooted)") + `
  JOIN files df ON df.id=d.file_id
 WHERE coalesce(cr.type_name,tb.type_name,'')<>'' AND ef.worktree=?1 AND df.worktree=?1 AND ef.language='csharp' AND df.language=ef.language
 GROUP BY ed.id
HAVING min(d.type_name)=max(d.type_name) AND min(d.rooted)=max(d.rooted)
UNION ALL
SELECT ed.id,ed.dst_name,ef.language,ed.syntax,r.type_name,ed.file_id,0,r.rooted,ed.arg_count
  FROM ` + results + `
  CROSS JOIN edges ed ON ed.id=r.edge_id
  CROSS JOIN files ef ON ef.id=ed.file_id
 WHERE r.type_name<>'' AND ef.worktree=?1
   AND NOT EXISTS (SELECT 1 FROM member_receivers m WHERE m.edge_id=r.edge_id)`
}

var (
	allDerivedReceivers     = derivedReceivers("member_receivers r", allResults)
	changedDerivedReceivers = derivedReceivers("_resolve_scope rs CROSS JOIN member_receivers r ON r.edge_id=rs.edge_id", "_resolve_scope rs CROSS JOIN call_results r ON r.edge_id=rs.edge_id")
)

func bindDerivedReceivers(ctx context.Context, c store.Conn, worktree string, m *resolveMaps) error {
	return scan(ctx, c, allDerivedReceivers+" RETURNING edge_id,type_name", func(rows *sql.Rows) error {
		var id, typ string
		if err := rows.Scan(&id, &typ); err != nil {
			return err
		}
		if typ != "dynamic" {
			m.edges[id].bound = true
		}
		return nil
	}, worktree)
}

// A field does not necessarily have a symbol row. Its type can also
// change when a using alias changes and its declaration stays intact.
func memberSignatures(ctx context.Context, c store.Conn, paths int, args []any, seqs map[string][]seqElem) error {
	return scan(ctx, c, `
SELECT f.path,tb.name,tb.member_owner,tb.type_name,tb.rooted
  FROM files f CROSS JOIN type_bindings tb ON tb.file_id=f.id
 WHERE f.worktree=? AND f.path IN (`+placeholders(paths)+`) AND tb.member_owner<>''
 ORDER BY f.path,tb.member_owner,tb.name,tb.type_name,tb.rooted`, func(rows *sql.Rows) error {
		var path, name, owner, typ string
		var rooted bool
		if err := rows.Scan(&path, &name, &owner, &typ, &rooted); err != nil {
			return err
		}
		if rooted {
			typ = "global::" + typ
		}
		key := path + "\x00" + name
		seqs[key] = append(seqs[key], seqElem{
			node: declarationKey{identity: "member\x00" + owner, resultType: typ},
			qn:   owner + "." + name,
		})
		return nil
	}, args...)
}
