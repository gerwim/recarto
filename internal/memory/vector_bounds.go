package memory

import (
	"context"
	"database/sql"
	"math"
	"sort"

	"github.com/gerwim/recarto/internal/store"
)

const (
	boundDimensions = 256
	// Each row uses 256 bytes for components, two float64 values and
	// an ID header. The 16 MiB budget excludes the ID strings.
	maxBoundedVectors = 56 * 1024
)

// A compact row approximates v by scale*code. We only use the approximation
// to rule out impossible winners. Every score returned to recall comes from
// the original float32 vector.
type vectorBound struct {
	id            string
	code          [boundDimensions]int8
	scale, radius float64
}

type vectorBounds []vectorBound

func buildVectorBounds(ids []string, vectors map[string][]float32) vectorBounds {
	bounds := make(vectorBounds, len(ids))
	for i, id := range ids {
		v := vectors[id]
		if len(v) != boundDimensions {
			return nil
		}
		var peak float64
		for _, x := range v {
			peak = max(peak, math.Abs(float64(x)))
		}
		if !(peak > 0 && peak <= 2) {
			return nil
		}
		row := &bounds[i]
		row.id = id
		row.scale = peak / 127
		var squared float64
		for j, x := range v {
			code := math.Round(float64(x) / row.scale)
			row.code[j] = int8(code)
			d := float64(x) - row.scale*code
			squared += d * d
		}
		row.radius = math.Sqrt(squared)
	}
	return bounds
}

// Cauchy-Schwarz bounds the error of q·v by ||q|| times the norm of
// the residual v - scale*code. For 256 components of magnitude <= 2
// and ||q|| <= 2, the sum of absolute products is <= 64. Pad both
// endpoints well beyond float64 rounding in the two dots and norms.
func (b *vectorBound) interval(q []float32, norm float64) (float64, float64) {
	values := (*[boundDimensions]float32)(q)
	// Four independent sums let the CPU overlap additions.
	var s0, s1, s2, s3 float64
	for j := 0; j < boundDimensions; j += 4 {
		s0 += float64(values[j]) * float64(b.code[j])
		s1 += float64(values[j+1]) * float64(b.code[j+1])
		s2 += float64(values[j+2]) * float64(b.code[j+2])
		s3 += float64(values[j+3]) * float64(b.code[j+3])
	}
	center := (s0 + s1 + s2 + s3) * b.scale
	delta := b.radius*norm + 1e-10
	return center - delta, center + delta
}

// At least k exact scores reach the kth largest lower bound. Keep
// overlapping intervals, including ties. Additional uncached vectors
// can only raise the cutoff. Lexical hits also need exact scores for
// the relevance floor, even when they can't reach the semantic top k.
func (bounds vectorBounds) candidates(ctx context.Context, r vectorRequest) []string {
	k := r.limit
	if len(r.query) != boundDimensions || k <= 0 || k >= len(bounds) {
		return nil
	}
	norm := vectorNorm(r.query)
	if !(norm > 0 && norm <= 2) {
		return nil
	}
	upper := make([]float64, len(bounds))
	best := make(vectorHeap, 0, k)
	for i := range bounds {
		if i%1024 == 0 && ctx.Err() != nil {
			return nil
		}
		row := &bounds[i]
		lo, hi := row.interval(r.query, norm)
		upper[i] = hi
		best.offer(vectorMatch{row.id, lo}, k)
	}
	cutoff := best[0].score
	// Bounds are in ID order. Mark the few lexical hits directly.
	for _, hit := range r.lexical {
		i := sort.Search(len(bounds), func(i int) bool { return bounds[i].id >= hit.ID })
		if i < len(bounds) && bounds[i].id == hit.ID {
			upper[i] = math.Inf(1)
		}
	}
	ids := make([]string, 0, k+len(r.lexical))
	for i, hi := range upper {
		if hi >= cutoff {
			ids = append(ids, bounds[i].id)
		}
	}
	return ids
}

// The revision check in this same transaction covers membership, kind
// and edits. A different process may have replaced derived rows with a
// different model. If any candidate is missing, rescan the entire prefix.
func (s *vectorSnapshot) readPrefix(ctx context.Context, db store.Conn, ids []string) (map[string][]float32, error) {
	if s.bounds == nil {
		return s.vectors, nil
	}
	// Prefer a sequential scan to individual lookups on a large tie.
	// An unbounded request also needs the full scan.
	if len(ids) == 0 || len(ids) > len(s.bounds)/3 {
		return nil, ctx.Err()
	}
	exact := make(map[string][]float32, len(ids))
	err := queryIn(ctx, db, `SELECT memory_id,vec FROM memory_vectors
         WHERE model=? AND memory_id IN (%s)`, ids, func(rows *sql.Rows) error {
		var id string
		var raw sql.RawBytes
		for rows.Next() {
			if err := rows.Scan(&id, &raw); err != nil {
				return err
			}
			if len(raw) == 4*boundDimensions {
				exact[id] = decodeVec(raw)
			}
		}
		return rows.Err()
	}, s.model)
	if err != nil || len(exact) != len(ids) {
		return nil, err
	}
	return exact, nil
}
