package graph

import (
	"cmp"
	"context"
	"database/sql"
	"slices"

	"github.com/gerwim/recarto/internal/store"
)

// RelatedMembers looks within the same indexed parent and file revision.
// Use the containment edges, since repeated type names within a file do
// not establish a shared owner. This is a local alternative to rerunning
// full graph search when a method has no resolved callees.
func (e *Engine) RelatedMembers(ctx context.Context, worktree string, anchor SearchResult, query string, limit int) ([]SearchResult, bool, error) {
	const maxMembers = 64
	if anchor.Ref() == "" || query == "" || limit <= 0 {
		return nil, false, nil
	}
	var candidates []SearchResult
	counts := map[string]int{}
	err := store.ReadRows(ctx, e.st.DB, `
SELECT n.id,n.name,n.qualified_name,n.kind,n.start_line,n.is_test,n.signature
  FROM edges owner
  CROSS JOIN edges child ON child.src_node_id=owner.src_node_id AND child.kind='contains'
  CROSS JOIN nodes n ON n.id=child.dst_node_id
  CROSS JOIN files f ON f.id=n.file_id
 WHERE owner.dst_node_id=? AND owner.kind='contains'
   AND f.worktree=? AND f.path=? AND f.content_hash=? LIMIT ?`,
		func(rows *sql.Rows) error {
			for rows.Next() {
				r := SearchResult{Path: anchor.Path, fileHash: anchor.fileHash, Language: anchor.Language}
				if err := rows.Scan(&r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Line, &r.isTest, &r.Signature); err != nil {
					return err
				}
				counts[r.QualifiedName]++
				candidates = append(candidates, r)
			}
			return nil
		}, anchor.NodeID, worktree, anchor.Path, anchor.fileHash, maxMembers+1)
	if err != nil {
		return nil, false, err
	}
	// A partial member list cannot establish overload identity.
	if len(candidates) > maxMembers {
		return nil, true, nil
	}
	words := searchWords(query, maxConceptTerms)
	ranked := candidates[:0]
	for _, r := range candidates {
		if r.NodeID == anchor.NodeID || counts[r.QualifiedName] != 1 || r.IsTest() || IsTypeKind(r.Kind) {
			continue
		}
		// A matching parameter alone is a weak connection: unrelated
		// operations frequently accept the same domain types.
		named := searchWords(r.Name, 16)
		for _, q := range words {
			for _, word := range named {
				if MatchesTerm(q, word, false) {
					r.Score++
					break
				}
			}
		}
		if r.Score > 0 {
			ranked = append(ranked, r)
		}
	}
	slices.SortFunc(ranked, func(a, b SearchResult) int {
		return cmp.Or(cmp.Compare(b.Score, a.Score), cmp.Compare(a.Line, b.Line), cmp.Compare(a.QualifiedName, b.QualifiedName))
	})
	return ranked[:min(len(ranked), limit)], len(ranked) > limit, nil
}
