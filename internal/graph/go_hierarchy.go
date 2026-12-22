package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/gerwim/recarto/internal/gomethods"
	"github.com/gerwim/recarto/internal/store"
)

func (q hierarchyQuery) goRoot(ref *SnippetCandidate) (gomethods.Root, bool) {
	var root gomethods.Root
	if q.language != "" && q.language != "go" || q.relation == "extends" {
		return root, false
	}
	switch q.kind {
	case "", "type":
	case "struct":
		if q.direction != "down" {
			return root, false
		}
	case "interface":
		if q.direction != "up" {
			return root, false
		}
	default:
		return root, false
	}
	if ref != nil {
		root.Name, root.Path, root.Line = ref.name, ref.Path, ref.StartLine
		return root, ref.language == "go" && ref.Kind == "type"
	}
	root.Name = q.symbol
	if i := lastDot(q.symbol); i > 0 {
		root.Package, root.Name = q.symbol[:i], q.symbol[i+1:]
	}
	return root, true
}

// Prefer resolved clauses, then method-set matches, then unresolved names.
// Insert before applying the shared page limit so a guessed base cannot
// displace an indexed declaration from another language.
func (q hierarchyQuery) addGo(ctx context.Context, db store.Conn, c *goMethodCache, ref *SnippetCandidate, hits []SearchResult) ([]SearchResult, error) {
	root, ok := q.goRoot(ref)
	if !ok {
		return hits, nil
	}
	at := slices.IndexFunc(hits, SearchResult.NameOnly)
	if at < 0 {
		at = len(hits)
	}
	if at == q.limit {
		return hits, nil
	}
	matches, err := c.candidates(ctx, db, q.worktree, root, q.direction == "up", q.files)
	if err != nil || len(matches) == 0 {
		return hits, err
	}
	data, err := json.Marshal(matches)
	if err != nil {
		return nil, err
	}
	var extra []SearchResult
	err = store.ReadRows(ctx, db, goTypeRows, func(rows *sql.Rows) error {
		for rows.Next() {
			var r SearchResult
			var pointer, isStruct bool
			if err := rows.Scan(&r.NodeID, &r.Name, &r.Path, &r.Line, &r.fileHash, &r.Signature, &r.isTest, &pointer, &isStruct); err != nil {
				return err
			}
			r.Language, r.QualifiedName, r.Kind = "go", r.Name, "type"
			if q.direction == "up" {
				r.Kind = "interface"
			} else if isStruct {
				r.Kind = "struct"
			}
			r.Relation, r.Match, r.origin = "implements", "methods", explicitMatch
			if pointer {
				r.Match = "pointer_methods"
			}
			extra = append(extra, r)
		}
		return nil
	}, string(data), q.worktree, q.kind, q.limit-at)
	if err != nil {
		return nil, err
	}
	hits = slices.Insert(hits, at, extra...)
	return hits[:min(len(hits), q.limit)], nil
}

// Reattach current node IDs and version hashes even for a cached method
// set. Multiple same-named roots can return the same declaration.
const goTypeRows = `SELECT n.id,n.name,f.path,n.start_line,f.content_hash,n.signature,n.is_test,
       min(m.value->>'Pointer'),m.value->>'Struct'
  FROM json_each(?) m
  CROSS JOIN files f ON f.worktree=? AND f.path=m.value->>'Path'
  CROSS JOIN nodes n ON n.file_id=f.id AND n.name=m.value->>'Name' AND n.start_line=m.value->>'Line'
 WHERE n.kind='type' AND n.name=n.qualified_name AND (?<>'struct' OR m.value->>'Struct')
 GROUP BY n.id
 ORDER BY n.is_test,n.name,f.path,n.start_line LIMIT ?`
