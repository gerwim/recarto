package memory

import (
	"cmp"
	"context"
	"database/sql"
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/store"
)

// bucket identifies a MinHash collision bucket.
type bucket struct {
	band int
	hash int64
}

// parseCursor decodes the "band,hash" dedup cursor; the zero value (-1, min)
// selects every bucket as "after the cursor".
func parseCursor(s string) bucket {
	def := bucket{band: -1, hash: -1 << 62}
	parts := strings.SplitN(s, ",", 2)
	if len(parts) != 2 {
		return def
	}
	bd, err1 := strconv.Atoi(parts[0])
	h, err2 := strconv.ParseInt(parts[1], 10, 64)
	if err1 != nil || err2 != nil {
		return def // corrupt cursor: restart from the beginning rather than mid-band
	}
	return bucket{band: bd, hash: h}
}

func formatCursor(b bucket) string {
	return strconv.Itoa(b.band) + "," + strconv.FormatInt(b.hash, 10)
}

// Read each candidate's text once even when two records share every band.
// Only join collision buckets back to the MinHash table. Most buckets
// contain a single note and do not require a lookup in memories.
const collisionsSQL = `WITH collisions AS (
 SELECT band,hash FROM memory_minhash
 WHERE (band,hash)>(?,?)
 GROUP BY band,hash HAVING count(*)>1
 ORDER BY band,hash LIMIT ?
)
SELECT b.band,b.hash,mh.memory_id FROM collisions b
CROSS JOIN memory_minhash mh ON mh.band=b.band AND mh.hash=b.hash
ORDER BY b.band,b.hash`

func collisionBands(ctx context.Context, c store.Conn, active liveSet, limit int) (map[string][]int, string, error) {
	raw, err := getMetaStr(ctx, c, metaDedupCursor, "")
	if err != nil {
		return nil, "", err
	}
	last := parseCursor(raw)
	groups := make(map[string][]int)
	count := 0
	err = store.ReadRows(ctx, c, collisionsSQL, func(rows *sql.Rows) error {
		for rows.Next() {
			var b bucket
			var id string
			if err := rows.Scan(&b.band, &b.hash, &id); err != nil {
				return err
			}
			if b != last {
				count++
				last = b
			}
			if row := active[id]; row != nil && !row.pending {
				groups[id] = append(groups[id], count)
			}
		}
		return nil
	}, last.band, last.hash, limit)
	next := ""
	if count == limit {
		next = formatCursor(last)
	}
	return groups, next, err
}

type dedupMember struct {
	row *candidate
	claim
	bands    []int
	shingles map[string]struct{}
}

func (m *dedupMember) words() map[string]struct{} {
	if m.shingles == nil {
		m.shingles = shingleSet(m.body)
	}
	return m.shingles
}

func (m *dedupMember) similarity(other *dedupMember) float64 {
	if m.row.kind != other.row.kind {
		return 0
	}
	score := 1.0
	if m.body != other.body {
		score = jaccard(m.words(), other.words())
	}
	if score < dedupThreshold || !m.compatible(m.row.kind, other.claim) {
		return 0
	}
	return score
}

func readMembers(ctx context.Context, c store.Conn, active liveSet, bands map[string][]int) ([]*dedupMember, error) {
	ids := slices.Sorted(maps.Keys(bands))
	members := make([]*dedupMember, 0, len(ids))
	err := queryIn(ctx, c, `SELECT m.id,`+claimColumns+` FROM memories m WHERE m.id IN (%s)`, ids, func(rows *sql.Rows) error {
		for rows.Next() {
			var id, extra string
			var m dedupMember
			if err := rows.Scan(&id, &m.title, &m.body, &m.branch, &extra); err != nil {
				return err
			}
			m.row, m.bands = active[id], bands[id]
			m.cause = memtext.Cause(extra)
			members = append(members, &m)
		}
		return nil
	})
	return members, err
}

// Fix canonical priority before grouping. Never switch to a new canonical
// midway through a cluster, which can collapse incompatible endpoints of
// an A≈B≈C chain. A saved pin takes precedence over incidental use.
func canonicalOrder(a, b *candidate) int {
	return cmp.Or(cmp.Compare(boolToInt(b.pinned), boolToInt(a.pinned)),
		cmp.Compare(b.reinforcement, a.reinforcement), cmp.Compare(b.confidence, a.confidence),
		cmp.Compare(b.createdAt, a.createdAt), cmp.Compare(a.id, b.id))
}

type leader struct {
	member *dedupMember
	group  *memoryMerge
	seen   *dedupMember
}

func closestLeader(m *dedupMember, byBand map[int][]*leader) *leader {
	var best *leader
	score := 0.0
	for _, band := range m.bands {
		for _, l := range byBand[band] {
			if l.seen == m {
				continue
			}
			l.seen = m
			sim := l.member.similarity(m)
			if sim > score || (sim == score && best != nil && canonicalOrder(l.member.row, best.member.row) < 0) {
				best = l
				score = sim
			}
		}
	}
	return best
}

func clusterMembers(ctx context.Context, members []*dedupMember) ([]*memoryMerge, error) {
	slices.SortFunc(members, func(a, b *dedupMember) int { return canonicalOrder(a.row, b.row) })
	byBand := map[int][]*leader{}
	var merges []*memoryMerge
	for _, m := range members {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		l := closestLeader(m, byBand)
		if l == nil {
			l = &leader{member: m}
			for _, band := range m.bands {
				byBand[band] = append(byBand[band], l)
			}
			continue
		}
		if l.group == nil {
			l.group = &memoryMerge{canonical: l.member.row}
			merges = append(merges, l.group)
		}
		l.group.duplicates = append(l.group.duplicates, m.row)
	}
	return merges, nil
}

type dedupPlan struct {
	merges            []*memoryMerge
	cursor            string
	removed, disputed int
}

// planDedup also updates the in-memory live set for budget planning.
// No database changes take place until the entire plan is ready.
func planDedup(ctx context.Context, c store.Conn, active liveSet, limit int, now int64) (dedupPlan, error) {
	var plan dedupPlan
	if len(active) < 2 {
		return plan, nil
	}
	bands, next, err := collisionBands(ctx, c, active, limit)
	if err != nil {
		return plan, err
	}
	plan.cursor = next
	if len(bands) < 2 {
		return plan, nil
	}
	members, err := readMembers(ctx, c, active, bands)
	if err != nil {
		return plan, err
	}
	plan.merges, err = clusterMembers(ctx, members)
	if err != nil {
		return plan, err
	}
	evidence, err := mergeEvidence(ctx, c, plan.merges)
	if err != nil {
		return plan, err
	}
	for _, group := range plan.merges {
		group.combine(evidence, now)
		for _, row := range group.duplicates {
			delete(active, row.id)
			plan.removed++
		}
		if group.disputed {
			delete(active, group.canonical.id)
			plan.disputed++
		}
	}
	return plan, nil
}
