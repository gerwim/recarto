//go:build retrieval_eval

package mcp

import "github.com/gerwim/recarto/internal/retrieval"

// Build only for offline comparisons. Normal clients see the versioned
// policy and cannot select one of the experimental controls.
func init() {
	passagePolicies["first"] = passagePolicy{selectPassages: firstBody}
	passagePolicies["fixed"] = passagePolicy{selectPassages: retrieval.Select}
	passagePolicies["calls"] = passagePolicy{expand: outgoingCalls, selectPassages: retrieval.Select}
}

func firstBody(_ retrieval.Query, candidates []retrieval.Candidate, capacity int, cost func(retrieval.Passage) int) []retrieval.Passage {
	for i, c := range candidates {
		d := c.Definition
		if d.Text == "" || len(d.Text) > capacity {
			continue
		}
		p := retrieval.Passage{Index: i, Text: d.Text, StartLine: d.StartLine}
		if cost(p) <= capacity {
			return []retrieval.Passage{p}
		}
	}
	return nil
}
