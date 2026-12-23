package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// Only lexical hits and members of matching owners can supply terms to
// a caller. A newly discovered caller cannot recruit more candidates.
type behaviorIndex map[string]*behaviorEvidence

// Use one index snapshot for lexical matches, members and calls. Release
// the snapshot before encoding the question and candidate descriptions.
func (e *Engine) behaviorHits(ctx context.Context, worktree string, q conceptQuery, kind, lang string, limit int) ([]conceptHit, error) {
	var hits []conceptHit
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		var err error
		hits, err = q.conceptHits(ctx, c, worktree, kind, lang, limit)
		if err != nil || len(hits) == 0 {
			return err
		}
		hits, err = expandBehavior(ctx, c, worktree, q, hits, kind, lang)
		return err
	})
	return hits, err
}

func expandBehavior(ctx context.Context, c store.Conn, worktree string, q conceptQuery, hits []conceptHit, kind, lang string) ([]conceptHit, error) {
	lex := newConceptRanker(q, nil)
	nodes := make([]*overviewNode, 0, conceptWindow)
	index := make(behaviorIndex)
	add := func(h *conceptHit) {
		h.behavior = lex.describe(h)
		index[h.result.NodeID] = h.behavior
		nodes = append(nodes, h.behavior.node)
	}

	// Bound expansion independently of the requested page size.
	const maxOwners = 8
	var owners []string
	for i := range min(len(hits), conceptWindow) {
		h := &hits[i]
		if ValueTier(h.result) != 0 {
			continue
		}
		add(h)
		if kind == "" && IsTypeKind(h.result.Kind) && h.behavior.name.count() >= 2 && len(owners) < maxOwners {
			owners = append(owners, h.result.NodeID)
		}
	}
	if len(owners) > 0 {
		members, err := index.members(ctx, c, worktree, owners)
		if err != nil {
			return nil, err
		}
		for _, h := range members {
			if index[h.result.NodeID] != nil || lang != "" && lang != h.result.Language {
				continue
			}
			add(&h)
			hits = append(hits, h)
		}
	}
	external, err := connectOverview(ctx, c, worktree, nodes)
	if err != nil {
		return nil, err
	}
	callers, err := overviewCallers(ctx, c, worktree, external, kind, lang, conceptWindow)
	if err != nil {
		return nil, err
	}
	for _, n := range callers {
		h := conceptHit{result: n.result, declaration: declarationTerms(n.result.Signature),
			location: strings.Join(searchWords(n.result.Path, 24), " ")}
		h.behavior = lex.describe(&h)
		h.behavior.node = n
		hits = append(hits, h)
	}
	compareBodies(hits)
	index.corroborate(hits, q.words)
	return hits, nil
}

// Keep each member in the exact indexed owner and worktree. Interleave
// the declarations so a large class cannot exhaust the window.
func (index behaviorIndex) members(ctx context.Context, c store.Conn, wt string, owners []string) ([]conceptHit, error) {
	data, err := json.Marshal(owners)
	if err != nil {
		return nil, err
	}
	var hits []conceptHit
	err = store.ReadRows(ctx, c, `
SELECT j.value, n.id, n.name, n.qualified_name, n.kind, f.language, f.path, n.start_line,
       f.content_hash, n.signature, t.declaration, t.location, t.documentation, n.body_form
  FROM json_each(?) j
 CROSS JOIN edges e ON e.src_node_id=j.value AND e.kind='contains'
 CROSS JOIN nodes n ON n.id=e.dst_node_id AND n.kind IN ('function','method','constructor')
 CROSS JOIN files f ON f.id=n.file_id AND f.worktree=?
 CROSS JOIN node_fts_rows m ON m.node_id=n.id
 CROSS JOIN nodes_fts_stem t ON t.rowid=m.fts_rowid
 WHERE n.is_test=0
 ORDER BY row_number() OVER (PARTITION BY j.key ORDER BY n.start_byte, n.id),j.key
 LIMIT ?`, func(rows *sql.Rows) error {
		for rows.Next() {
			var h conceptHit
			r := &h.result
			var owner string
			if err := rows.Scan(&owner, &r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path, &r.Line, &r.fileHash, &r.Signature, &h.declaration, &h.location, &h.documentation, &r.form); err != nil {
				return err
			}
			r.Score = index[owner].node.result.Score
			if ValueTier(*r) == 0 {
				hits = append(hits, h)
			}
		}
		return nil
	}, string(data), wt, conceptWindow)
	return hits, err
}
