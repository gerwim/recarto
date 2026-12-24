package graph

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"

	"github.com/gerwim/recarto/internal/store"
)

// The two masks identify which of the original results call this
// operation, or are called by it. A repeated call site only votes once.
type linkedOperation struct {
	conceptHit
	callers, callees uint16
	body             topicWords
	semantic         float64
}

// Expand a single hop within each shortlisted file. Bind each source to
// its indexed revision, require an unambiguous resolution, and get the
// original page in the same snapshot for a like-for-like comparison.
// These links affect ranking only. They are not reported as trace edges.
func (e *Engine) localOperations(ctx context.Context, wt string, top []*conceptHit) ([]linkedOperation, error) {
	top = top[:min(len(top), questionWindow)]
	ids := make([][2]string, len(top))
	for i, h := range top {
		ids[i] = [2]string{h.result.NodeID, h.result.fileHash}
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	var ops []linkedOperation
	err = store.ReadRows(ctx, e.st.DB, `
 WITH seed AS MATERIALIZED (
   SELECT j.key AS pos,n.id,n.file_id
     FROM json_each(?) j
     CROSS JOIN nodes n ON n.id=json_extract(j.value,'$[0]') AND n.is_test=0
     CROSS JOIN files f ON f.id=n.file_id AND f.worktree=?
       AND f.content_hash=json_extract(j.value,'$[1]') AND f.size<=?
 ), pairs AS (
   SELECT file_id,id,0 AS callers,0 AS callees,pos FROM seed WHERE pos<?
   UNION
   SELECT s.file_id, CASE WHEN e.src_node_id=s.id THEN e.dst_node_id ELSE e.src_node_id END,
     CASE WHEN e.src_node_id=s.id THEN 1 << s.pos ELSE 0 END,
     CASE WHEN e.dst_node_id=s.id THEN 1 << s.pos ELSE 0 END, s.pos
     FROM seed s
     CROSS JOIN edges e INDEXED BY idx_edges_file ON e.file_id=s.file_id
       AND e.kind='calls' AND (e.src_node_id=s.id OR e.dst_node_id=s.id)
     CROSS JOIN edge_candidates w ON w.edge_id=e.id AND w.dst_node_id=e.dst_node_id
     WHERE e.src_node_id<>e.dst_node_id AND w.confidence>=0.4
       AND NOT EXISTS (SELECT 1 FROM edge_candidates a WHERE a.edge_id=e.id
                       AND a.dst_node_id<>w.dst_node_id AND a.confidence>=0.4)
 ), votes AS (
   SELECT file_id,id,sum(callers) AS callers,sum(callees) AS callees,
     min(CASE WHEN callers=0 AND callees=0 THEN -1 ELSE pos END) AS first
     FROM pairs GROUP BY file_id,id
 )
 SELECT v.callers,v.callees,n.id,n.name,n.qualified_name,n.kind,f.language,f.path,
        n.start_line,n.start_byte,n.end_byte,f.content_hash,n.signature,
        coalesce(t.declaration,''),coalesce(t.location,''),coalesce(t.documentation,''),n.body_form
 FROM votes v
 CROSS JOIN nodes n ON n.id=v.id AND n.file_id=v.file_id AND n.is_test=0
 CROSS JOIN files f ON f.id=n.file_id
 CROSS JOIN node_fts_rows m ON m.node_id=n.id
 CROSS JOIN nodes_fts_stem t ON t.rowid=m.fts_rowid AND t.node_id=m.node_id
 WHERE v.first=-1 OR n.kind IN ('method','function','constructor','binding')
 ORDER BY v.first,f.path,n.start_byte,n.id
 LIMIT ?`, func(rows *sql.Rows) error {
		for rows.Next() {
			var op linkedOperation
			r := &op.result
			if err := rows.Scan(&op.callers, &op.callees, &r.NodeID, &r.Name, &r.QualifiedName, &r.Kind,
				&r.Language, &r.Path, &r.Line, &op.start, &op.end, &r.fileHash, &r.Signature,
				&op.declaration, &op.location, &op.documentation, &r.form); err != nil {
				return err
			}
			ops = append(ops, op)
		}
		return nil
	}, string(data), wt, maxEvidenceFile, questionPage, conceptWindow)
	return ops, err
}

// A call to an operation from many unrelated locations is less
// discriminating than a single delegation. Split credit over each
// seed's distinct callers and callees separately.
type localDegree struct{ in, out [questionWindow]int }

func (d *localDegree) count(op *linkedOperation) {
	for i := range questionWindow {
		if op.callers&(1<<i) != 0 {
			d.out[i]++
		}
		if op.callees&(1<<i) != 0 {
			d.in[i]++
		}
	}
}

func (d *localDegree) support(op *linkedOperation) float64 {
	var total float64
	for i := range questionWindow {
		if op.callers&(1<<i) != 0 {
			total += 1 / math.Sqrt(float64((i+1)*d.out[i]))
		}
		if op.callees&(1<<i) != 0 {
			total += 1 / math.Sqrt(float64((i+1)*d.in[i]))
		}
	}
	return total
}
