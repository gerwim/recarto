package graph

import (
	"context"
	"math"
	"strings"

	"github.com/gerwim/recarto/internal/store"
)

// A long question can match hundreds of thousands of declarations on a
// single word. FTS5 scores and sorts every hit before yielding the first
// result. First try a narrower set, provided we can bound the score of
// every omitted row. Counts and both searches share one read snapshot.
func (q conceptQuery) conceptHits(ctx context.Context, c store.Conn, worktree, kind, lang string, limit int) ([]conceptHit, error) {
	window := max(limit, conceptWindow)
	words := withSynonyms(q.words)
	pairs := compoundNames(q.words)
	match := orMatch(words)
	if pairs != "" {
		match += " OR " + pairs
	}
	query := textQuery{table: "nodes_fts_stem", match: match, describe: true, files: q.files}
	// A filtered or unusually large window often needs the whole list.
	if len(q.words) >= 2 && len(q.files) == 0 && kind == "" && lang == "" && window == conceptWindow {
		plan, err := planConcepts(ctx, c, words)
		if err != nil {
			return nil, err
		}
		if filter := plan.filter(match, pairs); filter != "" {
			narrow := query
			narrow.match = filter
			hits, err := textHits(ctx, c, worktree, narrow, kind, lang, window)
			if err != nil || len(hits) == window && hits[window-1].result.Score > plan.bound() {
				return hits, err
			}
		}
	}
	return textHits(ctx, c, worktree, query, kind, lang, window)
}

type conceptPlan struct {
	selective, common, paired []string
	base, single              float64
}

func planConcepts(ctx context.Context, c store.Conn, words []string) (conceptPlan, error) {
	var plan conceptPlan
	// FTS5 document frequencies are global. Positive row IDs bound the
	// document count even across worktrees and gaps left by deletes.
	var first, last int64
	if err := c.QueryRowContext(ctx, `SELECT
		coalesce((SELECT min(rowid) FROM nodes_fts_stem),0),
		coalesce((SELECT max(rowid) FROM nodes_fts_stem),0)`).Scan(&first, &last); err != nil {
		return plan, err
	}
	// A posting covering a few percent of a medium index can be worth
	// narrowing. Bound the threshold on both ends to avoid planning
	// tiny lists or scoring very long ones. Gaps can raise this estimate,
	// but only the score bound decides when it is safe to stop early.
	commonPosting := max(1024, min(4096, last/32))
	if first <= 0 || last < 4*commonPosting {
		return plan, nil
	}
	var small, large int64
	for _, word := range words {
		var count int64
		// Count exactly the phrase FTS5 will rank, including stemming.
		if err := c.QueryRowContext(ctx, "SELECT count(*) FROM nodes_fts_stem WHERE nodes_fts_stem MATCH ?",
			orMatch([]string{word})).Scan(&count); err != nil {
			return conceptPlan{}, err
		}
		if count < commonPosting {
			small += count
			plan.selective = append(plan.selective, word)
			continue
		}
		large += count
		plan.common = append(plan.common, word)
		score := phraseBound(last, count)
		if count >= last/8 {
			// Ubiquitous terms can occur together, e.g. a package path.
			plan.base += score
		} else {
			plan.paired = append(plan.paired, word)
			plan.single = max(plan.single, score)
		}
	}
	// Skip cheap lists, avoid a quadratic filter over many aliases,
	// and don't try a window that only a joined spelling could fill.
	if large < 3*commonPosting || len(plan.paired) > maxConceptTerms || len(plan.paired) < 2 && small < conceptWindow {
		return conceptPlan{}, nil
	}
	return plan, nil
}

// FTS5 BM25 fixes k1 at 1.2. With nonnegative column weights the
// frequency factor never exceeds k1+1. SQLite replaces nonpositive IDF
// with 1e-6. See https://sqlite.org/fts5.html#the_bm25_function.
func phraseBound(total, count int64) float64 {
	idf := math.Log((float64(total-count) + 0.5) / (float64(count) + 0.5))
	return 2.2 * max(1e-6, idf)
}

func (p conceptPlan) bound() float64 {
	// Leave room for rounding and require strict separation at the
	// boundary. Tied rows still need the full source-order comparison.
	return p.base + p.single + 1e-5
}

// Keep all selective phrases, joined identifiers, and matches of two
// or more paired terms. A rejected row can therefore score at most the
// sum of the ubiquitous terms plus the strongest single paired term.
// Put the restriction under NOT so only the original positive clauses
// contribute to rank. Never repeat a phrase as a positive boost.
func (p conceptPlan) filter(match, pairs string) string {
	if len(p.common) == 0 {
		return ""
	}
	var keep []string
	if len(p.selective) > 0 {
		keep = append(keep, orMatch(p.selective))
	}
	if pairs != "" {
		keep = append(keep, pairs)
	}
	for i := 1; i < len(p.paired); i++ {
		keep = append(keep, orMatch(p.paired[i:i+1])+" AND ("+orMatch(p.paired[:i])+")")
	}
	if len(keep) == 0 {
		return ""
	}
	return "(" + match + ") NOT ((" + orMatch(p.common) + ") NOT (" + strings.Join(keep, " OR ") + "))"
}
