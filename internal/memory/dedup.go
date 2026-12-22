package memory

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/memtext"
	"github.com/gerwim/recarto/internal/store"
)

// Bind each hash once. The band ordinals belong to the fingerprint format,
// independent of the memory and never supplied by the caller.
var bandValues = func() string {
	values := make([]string, lshBands)
	for b := range values {
		values[b] = fmt.Sprintf("(%d,?)", b)
	}
	return "WITH bands(band,hash) AS (VALUES " + strings.Join(values, ",") + ")"
}()

var insertBandsSQL = bandValues + `
	INSERT INTO memory_minhash(memory_id, band, hash)
	SELECT ?, band, hash FROM bands`

// Drive the query from the 32 (band, hash) pairs. Look up each matching
// memory only once, even when an exact copy collides on every band.
var dedupCandidatesSQL = bandValues + `, candidates AS (
	SELECT DISTINCT h.memory_id FROM bands b
	CROSS JOIN memory_minhash h ON h.band=b.band AND h.hash=b.hash
)
SELECT m.id, ` + claimColumns + ` FROM candidates c
CROSS JOIN memories m ON m.id=c.memory_id
WHERE m.kind=? AND m.status='active'`

func bandArgs(bands [lshBands]uint64, last string) []any {
	args := make([]any, lshBands+1)
	for b, hash := range bands {
		args[b] = int64(hash)
	}
	args[lshBands] = last
	return args
}

func insertBands(ctx context.Context, c store.Conn, id string, bands [lshBands]uint64) error {
	_, err := c.ExecContext(ctx, insertBandsSQL, bandArgs(bands, id)...)
	return err
}

type midCandidate struct {
	cc ConflictCandidate
	j  float64
}

func compareMiddle(a, b midCandidate) int {
	if a.j != b.j {
		return cmp.Compare(b.j, a.j)
	}
	return cmp.Compare(a.cc.ID, b.cc.ID)
}

// findNearDup uses MinHash to shortlist same-kind memories and exact Jaccard
// similarity to choose the closest match. Stable ID ties keep the result
// independent of insertion order, band order and the SQLite query plan.
func findNearDup(ctx context.Context, c store.Conn, nm NewMemory,
	bands [lshBands]uint64, set map[string]struct{}, excludeIDs map[string]bool, allowReinforce bool) (string, bool, []ConflictCandidate, error) {
	rows, err := c.QueryContext(ctx, dedupCandidatesSQL, bandArgs(bands, string(nm.Kind))...)
	if err != nil {
		return "", false, nil, err
	}
	defer func() { _ = rows.Close() }()

	want := nm.claim()
	var best string
	var score float64
	var mid []midCandidate
	var words memtext.TokenBuffer
	for rows.Next() {
		var id, extra string
		var candidate claim
		if err := rows.Scan(&id, &candidate.title, &candidate.body, &candidate.branch, &extra); err != nil {
			return "", false, nil, err
		}
		if excludeIDs[id] {
			continue
		}
		j := 1.0
		if nm.Body != candidate.body {
			j = shingleOverlap(set, words.Tokenize(candidate.body))
		}
		if allowReinforce && j >= dedupThreshold {
			candidate.cause = memtext.Cause(extra)
			if want.compatible(nm.Kind, candidate) {
				if j > score || (j == score && id < best) {
					best, score = id, j
				}
				continue
			}
		}
		advise := conflictKinds[nm.Kind] || (!allowReinforce && j >= dedupThreshold)
		if best != "" || j < conflictJaccardFloor || !advise {
			continue
		}

		// If reinforcement is disallowed, even a close match is advisory.
		cc := ConflictCandidate{ID: id, Title: candidate.title, Snippet: bodySnippet(candidate.body), Reason: "similar wording"}
		mid = append(mid, midCandidate{cc: cc, j: j})
		slices.SortFunc(mid, compareMiddle)
		if len(mid) > maxConflictCandidates {
			mid = mid[:maxConflictCandidates]
		}
	}
	if err := rows.Err(); err != nil {
		return "", false, nil, err
	}
	if best != "" {
		return best, true, nil, nil
	}
	out := make([]ConflictCandidate, len(mid))
	for i, m := range mid {
		out[i] = m.cc
	}
	return "", false, out, nil
}
