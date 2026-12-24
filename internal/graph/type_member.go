package graph

import (
	"context"
	"database/sql"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/parse"
	"github.com/gerwim/recarto/internal/store"
)

// TypeMember suggests one operation within the supplied type declarations.
// The caller retains the declarations (including ambiguous names). An
// incomplete list of members must never be used to resolve an overload.
func (e *Engine) TypeMember(ctx context.Context, worktree string, owners []SearchResult, query string, byteLimit int) (SearchResult, SourceDefinition, error) {
	const maxMembers = 96
	q := parseConcept(query)
	if len(q.words) == 0 || len(owners) == 0 || len(owners) > questionPage || byteLimit <= 0 {
		return SearchResult{}, SourceDefinition{}, nil
	}
	var hits []conceptHit
	err := e.st.ReadTx(ctx, func(c store.Conn) error {
		for _, o := range owners {
			if !IsTypeKind(o.Kind) || ValueTier(o) != 0 || o.Ref() == "" {
				continue
			}
			err := memberHits(ctx, c, worktree, o, maxMembers+1-len(hits), &hits)
			if err != nil || len(hits) > maxMembers {
				return err
			}
		}
		return nil
	})
	if err != nil || len(hits) > maxMembers || len(hits) == 0 {
		return SearchResult{}, SourceDefinition{}, err
	}

	// Rank without holding a read transaction. A method name can express
	// the requested action in a different form from the question.
	q.explain = true
	mode := searchMode()
	var model *embedding.Model
	if mode != lexicalOnly {
		model = embedding.Default()
	}
	r := newConceptRanker(q, model)
	lexical := newConceptRanker(q, nil)
	ranked, counts := r.memberWindow(lexical, hits)
	if len(ranked) == 0 {
		return SearchResult{}, SourceDefinition{}, nil
	}
	candidates := make([]SearchResult, len(ranked))
	for i, h := range ranked {
		candidates[i] = h.result
	}
	defs, _, err := e.ReadEvidence(ctx, worktree, candidates, byteLimit)
	if err != nil || len(defs) != len(candidates) {
		return SearchResult{}, SourceDefinition{}, err
	}
	if mode == contextualSimilarity && len(ranked) > 1 {
		if err := e.rankQuestion(ctx, q, ranked); err != nil {
			return SearchResult{}, SourceDefinition{}, err
		}
	}
	for _, h := range ranked {
		h.result.Score = r.memberScore(lexical, h, defs[h.result.Ref()])
	}
	slices.SortStableFunc(ranked, compareConcepts)
	best := ranked[0].result
	if best.Score == 0 || counts[best.QualifiedName] > 1 || len(ranked) > 1 && ranked[1].result.Score == best.Score {
		return SearchResult{}, SourceDefinition{}, nil
	}
	best.Relation = "member"
	return best, defs[best.Ref()], nil
}

// Count declarations before filtering. A sibling signature with no
// body still makes a spelling ambiguous.
func (r *conceptRanker) memberWindow(lexical *conceptRanker, hits []conceptHit) ([]*conceptHit, map[string]int) {
	counts := map[string]int{}
	var ranked []*conceptHit
	for i := range hits {
		h := &hits[i]
		counts[h.result.QualifiedName]++
		if h.result.IsTest() || h.result.form == parse.BodyUnknown {
			continue
		}
		// With no matching action, require several distinct terms in the
		// documentation before considering the implementation.
		if r.matching(searchWords(h.result.Name, 24)) == 0 && lexical.matching(strings.Fields(h.documentation)).count() < 3 {
			continue
		}
		h.result.Score = r.scoreFields(h, 0).score
		ranked = append(ranked, h)
	}
	slices.SortStableFunc(ranked, compareConcepts)
	return ranked[:min(len(ranked), questionWindow)], counts
}

// Repetition cannot make a method more relevant. Count each term once
// across all fields, with a second vote for a direct action name. A
// semantic name match alone never authorizes extra source.
func (r *conceptRanker) memberScore(lexical *conceptRanker, h *conceptHit, body SourceDefinition) float64 {
	title := searchWords(h.result.Name, 24)
	direct := lexical.matching(title)
	words := direct | lexical.matching(strings.Fields(h.documentation))
	if len(body.Statements) == 0 {
		words |= lexical.matching(searchWords(body.Text, 256))
	} else {
		// Include a leading description and complete statements. Incidental
		// comments between statements are a weak reason to choose a method.
		words |= lexical.matching(searchWords(body.Text[:body.Statements[0].Start], 64))
		for _, s := range body.Statements {
			words |= lexical.matching(searchWords(body.Text[s.Start:s.End], 64))
		}
	}
	matched := words | r.matching(title)
	if words == 0 || matched.count() < min(2, len(r.words)) {
		return 0
	}
	return h.result.Score + float64(matched.count()+direct.count())/float64(len(r.words))
}

// Require containment for nested methods. A detached receiver can also
// establish ownership when the type is unique in this exact file and
// the fully qualified name agrees. An inherent impl is a separate
// container. Its unqualified receiver, scope and file must all agree.
func memberHits(ctx context.Context, c store.Conn, worktree string, o SearchResult, limit int, hits *[]conceptHit) error {
	return store.ReadRows(ctx, c, `
SELECT n.id,n.name,n.qualified_name,n.kind,n.start_line,n.is_test,n.signature,n.body_form,
       COALESCE(t.declaration,''),COALESCE(t.documentation,'')
  FROM nodes o
  JOIN files f ON f.id=o.file_id
  JOIN nodes n ON n.file_id=f.id
  LEFT JOIN edges parent ON parent.dst_node_id=n.id AND parent.kind='contains'
  LEFT JOIN node_fts_rows m ON m.node_id=n.id
  LEFT JOIN nodes_fts_stem t ON t.rowid=m.fts_rowid AND t.node_id=m.node_id
 WHERE o.id=? AND o.kind=? AND o.qualified_name=? AND f.worktree=? AND f.path=? AND f.content_hash=?
   AND n.kind IN ('method','function','constructor')
   AND (parent.src_node_id=o.id OR (
        n.kind='method' AND n.parent_name=o.name
        AND n.qualified_name=o.qualified_name || '.' || n.name
        AND (
            (parent.src_node_id IS NULL AND NOT EXISTS (
                 SELECT 1 FROM nodes other WHERE other.file_id=o.file_id AND other.name=o.name AND other.id<>o.id))
            OR (o.kind IN ('struct','enum') AND EXISTS (
                 SELECT 1 FROM nodes block WHERE block.id=parent.src_node_id AND block.file_id=o.file_id
                   AND block.kind='impl' AND block.dispatch='inherent' AND block.qualified_name=o.qualified_name)
                AND NOT EXISTS (
                 SELECT 1 FROM nodes other WHERE other.file_id=o.file_id AND other.id<>o.id
                   AND other.qualified_name=o.qualified_name AND other.kind IN ('type','trait','struct','enum')))
        )))
 ORDER BY n.start_byte,n.id LIMIT ?`,
		func(rows *sql.Rows) error {
			for rows.Next() {
				var h conceptHit
				s := &h.result
				s.Path, s.fileHash, s.Language = o.Path, o.fileHash, o.Language
				if err := rows.Scan(&s.NodeID, &s.Name, &s.QualifiedName, &s.Kind, &s.Line, &s.isTest, &s.Signature,
					&s.form, &h.declaration, &h.documentation); err != nil {
					return err
				}
				*hits = append(*hits, h)
			}
			return nil
		}, o.NodeID, o.Kind, o.QualifiedName, worktree, o.Path, o.fileHash, limit)
}
