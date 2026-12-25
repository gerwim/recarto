package graph

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/terms"
)

// Bound the number of lexical seeds whose incoming edges we read.
// This is independent of the smaller window for semantic reranking.
const overviewWindow = 2048

// Rank within each structural source before imposing the graph budget.
// Thousands of named helpers must not displace methods that match only
// through their owner. Keep the original BM25 order within each source
// and as the final tie-break for the coverage ranker.
func overviewCandidates(ctx context.Context, c store.Conn, worktree string, words []string, kind, lang string) ([]*overviewNode, error) {
	query := textQuery{
		table:     "nodes_fts_stem",
		match:     "{name qualified_name location} : (" + joinMatch(words, " AND ") + ")",
		structure: true,
	}
	var hits []conceptHit
	err := query.scan(ctx, c, worktree, kind, lang, func(h conceptHit) bool {
		if ValueTier(h.result) == 0 {
			hits = append(hits, h)
			if len(hits) == 2*overviewWindow {
				hits = sampleOverview(hits, overviewWindow)
			}
		}
		return true
	})
	if err != nil {
		return nil, err
	}
	hits = sampleOverview(hits, overviewWindow)
	// A directory alone is insufficient evidence of a shared topic.
	if !slices.ContainsFunc(hits, func(h conceptHit) bool { return h.topic >= topicInScope }) {
		return nil, nil
	}
	nodes := make([]*overviewNode, len(hits))
	for i, h := range hits {
		nodes[i] = newOverviewNode(h.result, h.topic)
	}
	return nodes, nil
}

// Interleave independent lists by rank. Sparse lists yield all unused
// capacity to the others. A later batch can only push a discarded item
// further down its own list, so memory stays bounded as the index grows.
func sampleOverview(hits []conceptHit, window int) []conceptHit {
	hits = trimTextHits(hits, len(hits))
	if len(hits) <= window {
		return hits
	}
	const (
		declaration = iota
		name
		owner
		path
		sourceCount
	)
	var ranks [sourceCount]int
	for i, h := range hits {
		var source int
		switch {
		case h.topic == topicInPath:
			source = path
		case IsTypeKind(h.result.Kind):
			source = declaration
		case h.topic >= topicInName:
			source = name
		default:
			source = owner
		}
		hits[i].priority = ranks[source]
		ranks[source]++
	}
	slices.SortStableFunc(hits, func(a, b conceptHit) int { return cmp.Compare(a.priority, b.priority) })
	return trimTextHits(hits[:window], window)
}

// All terms are present in the structural fields. Distinguish a method
// named after the feature from one in a matching type or directory.
type topicMatch uint8

const (
	topicByCall topicMatch = iota
	topicInPath
	topicInScope
	topicInName
	topicExact
)

// Highlight markers come from the same MATCH query as the document.
// Compare the split name once, even when the index also holds its raw
// spelling (e.g. a snake_case name has both forms).
func matchTopic(name, parent, highlighted, qualified string) topicMatch {
	if !strings.ContainsRune(highlighted, 1) {
		// Only the immediate owner establishes membership. A shared
		// namespace is as broad as a directory.
		if parent != "" && strings.ContainsRune(qualified, 1) {
			marked := strings.ToLower(qualified)
			for _, term := range splitWords(terms.CodeWords(parent), 32, nil) {
				if strings.Contains(marked, "\x01"+term+"\x02") {
					return topicInScope
				}
			}
		}
		return topicInPath
	}
	marked := strings.ToLower(highlighted)
	for _, term := range splitWords(terms.CodeWords(name), 32, nil) {
		if !strings.Contains(marked, "\x01"+term+"\x02") {
			return topicInName
		}
	}
	return topicExact
}
