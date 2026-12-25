package graph

import (
	"cmp"
	"slices"

	"github.com/gerwim/recarto/internal/parse"
)

// Keep the original root marker so a type borrowed from another file is
// never interpreted relative to a different namespace on the way back.
func resultTypeName(t parse.TypeName) string {
	if t.Rooted && t.Name != "" {
		return "global::" + t.Name
	}
	return t.Name
}

// Bounding the number of dependent calls bounds work on generated chains.
// A receiver can only depend on a call that ended before it started.
const maxResultDepth = 4

type resultRow struct {
	edge, producer int
	index, count   int
	awaited        bool
}

// Link a call to the closest in-scope expression that supplied its receiver.
// Keep the producer and its callers linked even when the type is unknown:
// an edit may later add the declaration or make it unambiguous.
func (g *fileGraph) addResults(res parse.Result, calls map[uint]int) {
	byName := make(map[string][]int)
	for i, r := range res.Results {
		if _, ok := calls[r.ProducerEnd]; ok {
			byName[r.Name] = append(byName[r.Name], i)
		}
	}
	// A nested function can declare a parameter with the same name as
	// an inferred local. Preserve its narrower, explicit type binding.
	bindings := make(map[string][]bindingRow)
	for _, b := range g.bindings {
		if len(byName[b.name]) > 0 {
			bindings[b.name] = append(bindings[b.name], b)
		}
	}
	var matches []resultRow
	for i, ed := range res.Edges {
		if ed.Kind != "calls" || ed.Recv == "" || ed.Syntax == "new" || ed.Rooted {
			continue
		}
		name := ed.Recv
		if ed.Member != nil {
			name = ed.Member.Receiver
		}
		best := -1
		for _, id := range byName[name] {
			use := res.Results[id]
			if use.StartByte <= ed.StartByte && ed.StartByte < use.ScopeEnd && (best < 0 || use.StartByte > res.Results[best].StartByte) {
				best = id
			}
		}
		if best < 0 {
			continue
		}
		use := res.Results[best]
		if slices.ContainsFunc(bindings[name], func(b bindingRow) bool {
			pos := int64(ed.StartByte)
			return b.scopeStart >= int64(use.StartByte) && b.scopeStart <= pos && pos < b.scopeEnd
		}) {
			continue
		}
		producer := calls[use.ProducerEnd]
		if res.Edges[producer].StartByte >= ed.StartByte {
			continue
		}
		matches = append(matches, resultRow{edge: i, producer: producer, awaited: use.Awaited, index: use.Index, count: max(1, use.Count)})
	}
	if len(matches) == 0 {
		return
	}
	slices.SortFunc(matches, func(x, y resultRow) int { return cmp.Compare(res.Edges[x.edge].StartByte, res.Edges[y.edge].StartByte) })
	depth := make(map[int]int)
	for _, match := range matches {
		depth[match.edge] = depth[match.producer] + 1
		if depth[match.edge] > maxResultDepth {
			continue
		}
		g.edges[match.edge].syntax = "result"
		g.results = append(g.results, match)
	}
}
