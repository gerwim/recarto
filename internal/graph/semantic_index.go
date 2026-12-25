package graph

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"slices"

	"github.com/gerwim/recarto/internal/embedding"
	"github.com/gerwim/recarto/internal/store"
)

type semanticCandidate struct {
	path  string
	id    int64
	score float32
}

// Keep just the best window and one buffer of contenders. The scan is
// ordered by file and declaration. Stable trimming preserves that order
// at a tied cutoff without retaining the rest of the repository.
type semanticPool struct {
	projection *embedding.Projection
	limit      int
	minimum    float32
	top        []semanticCandidate
}

func (p *semanticPool) trim() {
	slices.SortStableFunc(p.top, func(l, r semanticCandidate) int { return cmp.Compare(r.score, l.score) })
	p.top = p.top[:min(p.limit, len(p.top))]
}

func (p *semanticPool) scan(ctx context.Context, path string, data []byte) error {
	if p.limit <= 0 {
		return nil
	}
	for i := 0; len(data) >= documentHeader; i++ {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		row := int64(binary.LittleEndian.Uint64(data))
		n := int(binary.LittleEndian.Uint16(data[8:]))
		data = data[documentHeader:]
		if len(data) < n {
			break
		}
		score := p.projection.Similarity(data[:n])
		data = data[n:]
		if row <= 0 || score <= 0 || score < p.minimum || len(p.top) >= p.limit && score <= p.top[p.limit-1].score {
			continue
		}
		p.top = append(p.top, semanticCandidate{path, row, score})
		if len(p.top) == p.limit || len(p.top) == 2*p.limit {
			p.trim()
		}
	}
	return nil
}

// Scan and hydrate in the same SQLite snapshot. Resolve only the retained
// row IDs, checking their ownership before returning any graph evidence.
func (p *semanticPool) find(ctx context.Context, c store.Conn, wt, lang string) ([]conceptHit, error) {
	err := store.ReadRows(ctx, c, `
 SELECT path, documents FROM semantic_files
 WHERE worktree=? AND recipe=? AND (?='' OR language=?) AND documents IS NOT NULL
 ORDER BY path`, func(rows *sql.Rows) error {
		var path string
		var data sql.RawBytes
		for rows.Next() {
			if err := rows.Scan(&path, &data); err != nil {
				return err
			}
			if err := p.scan(ctx, path, data); err != nil {
				return err
			}
		}
		return nil
	}, wt, semanticRecipe, lang, lang)
	if err != nil || len(p.top) == 0 {
		return nil, err
	}
	p.trim()
	ids := make([]int64, len(p.top))
	for i, x := range p.top {
		ids[i] = x.id
	}
	data, err := json.Marshal(ids)
	if err != nil {
		return nil, err
	}
	var hits []conceptHit
	err = store.ReadRows(ctx, c, `
 SELECT j.key, n.id, n.name, n.qualified_name, n.kind, f.language, f.path, n.start_line,
        n.start_byte, n.end_byte, f.content_hash, n.signature, coalesce(t.declaration,''),
        coalesce(t.location,''), coalesce(t.documentation,''), n.body_form
 FROM json_each(?) j
 CROSS JOIN nodes_fts_stem t ON t.rowid=j.value
 CROSS JOIN node_fts_rows m ON m.fts_rowid=j.value AND m.node_id=t.node_id
 CROSS JOIN nodes n ON n.id=t.node_id
 CROSS JOIN files f ON f.id=n.file_id
 WHERE f.worktree=? AND (?='' OR f.language=?) AND n.is_test=0
 ORDER BY j.key`, func(rows *sql.Rows) error {
		for rows.Next() {
			var h conceptHit
			var index int
			r := &h.result
			if err := rows.Scan(&index, &r.NodeID, &r.Name, &r.QualifiedName, &r.Kind, &r.Language, &r.Path, &r.Line,
				&h.start, &h.end, &r.fileHash, &r.Signature, &h.declaration, &h.location, &h.documentation, &r.form); err != nil {
				return err
			}
			if r.Path != p.top[index].path || !semanticKind(r.Kind) {
				continue
			}
			r.Score = float64(p.top[index].score)
			hits = append(hits, h)
		}
		return nil
	}, string(data), wt, lang, lang)
	return hits, err
}
