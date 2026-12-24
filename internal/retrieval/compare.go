package retrieval

import (
	"cmp"
	"slices"
)

// CompareDefinitions shows one complete definition or statement window
// for every alternative, in the original order. No candidate can win at
// the expense of another's only affordable representation.
func CompareDefinitions(q Query, candidates []Candidate, capacity int, cost func(Passage) int) []Passage {
	if len(candidates) < 2 || capacity <= 0 || len(q.residual) == 0 {
		return nil
	}
	type variants struct {
		index   int
		least   int
		options []option
	}
	groups := make([]variants, len(candidates))
	m := matcher{q, make(map[string]coverage)}
	for i, c := range candidates {
		if c.Origin != Subject || c.Definition.Text == "" {
			return nil
		}
		g := &groups[i]
		g.index = i
		g.least = capacity
		for _, o := range m.options(i, c, 0, capacity, nil) {
			o.cost = cost(o.Passage)
			if o.cost <= capacity {
				g.least = min(g.least, o.cost)
				g.options = append(g.options, o)
			}
		}
		if len(g.options) == 0 {
			return nil
		}
		// Reserve the cheapest choice before considering the next definition.
		capacity -= g.least
	}
	// Spend the remaining space on short definitions first. A thin
	// forwarding method can often fit beside a larger branch.
	slices.SortStableFunc(groups, func(a, b variants) int {
		return cmp.Compare(len(candidates[a.index].Definition.Text), len(candidates[b.index].Definition.Text))
	})
	chosen := make([]Passage, len(groups))
	var supported coverage
	shared := ^coverage(0)
	for _, g := range groups {
		capacity += g.least
		var best selection
		for _, o := range g.options {
			if o.cost <= capacity {
				score := q.primaryScore(o, &alternatives{source: candidates[g.index]})
				if !o.Excerpt {
					// A header can carry the receiver or a build condition.
					score++
				}
				best.consider(score, o.cost, o, nil)
			}
		}
		p := best.passages[0]
		words := m.match(p.Text)
		supported |= words
		if p.Excerpt {
			shared = 0
		}
		shared &= words
		chosen[g.index] = p
		capacity -= best.cost
	}
	// A lone incidental match is insufficient. A shared term is useful
	// for comparison when all the complete definitions fit.
	if q.support(supported) < 2 && shared == 0 {
		return nil
	}
	return chosen
}
