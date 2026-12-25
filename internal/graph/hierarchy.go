package graph

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

const typeEdgeKinds = `('extends', 'implements')`

// Implementations looks up direct subtypes (down) or supertypes (up).
// A versioned reference selects a specific definition. A name can also
// match a base in a library that is not part of this index.
func (e *Engine) Implementations(ctx context.Context, worktree, symbol, direction string, limit int) ([]SearchResult, error) {
	if direction == "" {
		direction = "down"
	}
	if direction != "up" && direction != "down" {
		return nil, fmt.Errorf("direction must be up or down")
	}
	if limit <= 0 {
		limit = DefaultListLimit
	}
	q := hierarchyQuery{worktree: worktree, symbol: ReferenceName(symbol), direction: direction, limit: limit}
	if q.symbol == "" {
		return nil, nil
	}
	hits, err := q.read(ctx, e)
	if err == nil {
		_ = e.led.Incr(ctx, "lifetime", "graph_queries", 1)
	}
	return hits, err
}

type hierarchyQuery struct {
	worktree, symbol, direction string
	limit                       int
	kind, language, relation    string
	files                       []string
	requireSource               bool
}

// Type questions use the same direct edges as find_implementations. A
// search result must have a source location, whereas task context can
// also show an unresolved base with an explicit name-only marker.
func (e *Engine) typeMatches(ctx context.Context, worktree string, h TaskHints, kind, lang string, limit int, requireSource bool) ([]SearchResult, error) {
	if len(h.Names) != 1 {
		return nil, nil
	}
	if kind == "" {
		kind = h.Kind
	}
	q := hierarchyQuery{
		worktree: worktree, symbol: h.Names[0], direction: h.Direction, limit: limit,
		kind: kind, language: lang, relation: h.Relation, files: h.Files, requireSource: requireSource,
	}
	hits, err := q.read(ctx, e)
	for i, hit := range hits {
		if !hit.NameOnly() {
			hits[i].origin = explicitMatch
		}
	}
	return hits, err
}

// Keep reference validation, type edges and any structural Go matches
// on the same version of the graph.
func (q hierarchyQuery) read(ctx context.Context, e *Engine) ([]SearchResult, error) {
	var out []SearchResult
	err := e.st.ReadTx(ctx, func(db store.Conn) error {
		cond, params := declarationSymbol(q.symbol)
		roots := `SELECT n.id FROM nodes n JOIN files f ON f.id=n.file_id WHERE f.worktree=? AND ` + cond
		args := append([]any{q.worktree}, params...)
		var ref *SnippetCandidate
		if strings.HasPrefix(q.symbol, "ref:") {
			defs, _, err := definitionRows(ctx, db, q.worktree, "", q.symbol, 1)
			if err != nil || len(defs) == 0 {
				return err
			}
			ref = &defs[0]
			roots, args = "SELECT ?", []any{ref.id}
			if ref.language == "csharp" && IsTypeKind(ref.Kind) {
				roots += ` UNION ALL SELECT peer.id FROM nodes part ` + partialPeers + ` WHERE part.id=?`
				args = append(args, ref.id)
			}
			if q.direction == "up" && ref.language == "rust" && IsTypeKind(ref.Kind) {
				roots += rustImplRoots
				args = append(args, q.worktree, ref.QualifiedName, ref.Path, ref.id)
			}
		}
		hits, err := q.relations(ctx, db, roots, args, ref == nil)
		if err != nil {
			return err
		}
		out, err = q.addGo(ctx, db, &e.goMethods, ref, hits)
		return err
	})
	return out, err
}

// Rust records trait edges on impl blocks separate from the type. Only
// include other files when the qualified type is unique in this worktree.
const rustImplRoots = `
 UNION ALL
 SELECT n.id FROM nodes n JOIN files f ON f.id=n.file_id
  WHERE f.worktree=? AND f.language='rust' AND n.kind='impl' AND n.qualified_name=?
    AND (f.path=? OR NOT EXISTS (
         SELECT 1 FROM nodes other JOIN files ofile ON ofile.id=other.file_id
          WHERE other.qualified_name=n.qualified_name AND other.id<>?
            AND other.kind IN ('type','trait','struct','enum')
            AND ofile.worktree=f.worktree AND ofile.language='rust'))`

// C# records both clauses of "class C : Base, IFoo" as extends. A known
// interface and the source kind distinguish implementation from inheritance.
const relationSQL = `CASE WHEN src.kind='impl'
                      OR (dst.kind='interface' AND src.kind IN ('class','struct','record','enum'))
                      THEN 'implements' ELSE e.kind END`

const supertypesSQL = `
SELECT DISTINCT COALESCE(dst.id,''), COALESCE(dst.name,e.dst_name) AS name,
       COALESCE(dst.qualified_name, CASE WHEN e.dst_recv<>'' THEN e.dst_recv||'.'||e.dst_name ELSE '' END) AS qual,
       COALESCE(dst.kind,''), COALESCE(df.language,''), COALESCE(df.path,'') AS path,
       COALESCE(dst.start_line,0) AS line, COALESCE(df.content_hash,''),
       COALESCE(dst.is_test,0) AS test, COALESCE(dst.signature,''),
       ` + relationSQL + ` AS relation, dst.id IS NULL AS missing
  FROM edges e
  CROSS JOIN nodes src ON src.id=e.src_node_id
  CROSS JOIN files sf ON sf.id=src.file_id
  LEFT JOIN nodes dst ON dst.id=e.dst_node_id
  LEFT JOIN files df ON df.id=dst.file_id
 WHERE e.kind IN ` + typeEdgeKinds + ` AND (dst.id IS NULL OR df.worktree=sf.worktree)
   AND e.src_node_id IN (SELECT id FROM roots)`

// A class can mention several bases with the same leaf name. Group by
// declaration before limiting the page and prefer any resolved evidence.
const subtypesSQL = `
SELECT src.id, src.name AS name, src.qualified_name AS qual, src.kind, sf.language,
       sf.path AS path, src.start_line AS line, sf.content_hash, src.is_test AS test,
       src.signature, max(` + relationSQL + `) AS relation,
       min(e.dst_node_id IS NULL) AS missing
  FROM edges e
  CROSS JOIN nodes src ON src.id=e.src_node_id
  CROSS JOIN files sf ON sf.id=src.file_id
  LEFT JOIN nodes dst ON dst.id=e.dst_node_id
 WHERE e.kind IN ` + typeEdgeKinds + ` AND sf.worktree=?
   AND (e.dst_node_id IN (SELECT id FROM roots)`

func (q hierarchyQuery) relations(ctx context.Context, db store.Conn, roots string, args []any, names bool) ([]SearchResult, error) {
	stmt := "WITH roots(id) AS (" + roots + ")"
	if q.direction == "up" {
		stmt += supertypesSQL
	} else {
		stmt += subtypesSQL
		args = append(args, q.worktree)
		if names {
			stmt += " OR (e.dst_node_id IS NULL AND (e.dst_name=?"
			args = append(args, q.symbol)
			if i := lastDot(q.symbol); i > 0 {
				stmt += " OR (e.dst_name=? AND e.dst_recv=?)"
				args = append(args, q.symbol[i+1:], q.symbol[:i])
			}
			stmt += "))"
		}
		stmt += ")"
	}
	stmt, args = q.filter(stmt, args)
	if q.direction == "up" {
		stmt += " ORDER BY missing, test, name, path, line, relation, qual"
	} else {
		stmt += " GROUP BY src.id ORDER BY missing, test, qual, path, line, src.start_byte"
	}
	var out []SearchResult
	err := store.ReadRows(ctx, db, stmt+" LIMIT ?", func(rows *sql.Rows) error {
		for rows.Next() {
			var r SearchResult
			var missing bool
			if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path,
				&r.Line, &r.fileHash, &r.isTest, &r.Signature, &r.Relation, &missing); err != nil {
				return err
			}
			if missing {
				r.Match = "name"
			}
			out = append(out, r)
		}
		return nil
	}, append(args, q.limit)...)
	return out, err
}

// Apply the requested result filters before the hierarchy limit. Named
// files scope the source of the clause in both directions.
func (q hierarchyQuery) filter(stmt string, args []any) (string, []any) {
	node, file := "src", "sf"
	if q.direction == "up" {
		node, file = "dst", "df"
		if q.requireSource {
			stmt += " AND dst.id IS NOT NULL"
		}
	}
	if q.kind != "" {
		stmt += " AND " + node + ".kind=?"
		args = append(args, q.kind)
	}
	if q.language != "" {
		stmt += " AND " + file + ".language=?"
		args = append(args, q.language)
	}
	if q.relation != "" {
		// In C# a colon alone cannot distinguish an external interface
		// from a class. Keep that evidence marked as name-only.
		stmt += " AND (" + relationSQL + "=? OR (dst.id IS NULL AND sf.language='csharp'))"
		args = append(args, q.relation)
	}
	if len(q.files) > 0 {
		stmt += " AND sf.path IN (" + strings.Repeat("?,", len(q.files)-1) + "?)"
		for _, path := range q.files {
			args = append(args, path)
		}
	}
	return stmt, args
}
