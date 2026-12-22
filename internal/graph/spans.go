package graph

import (
	"cmp"
	"slices"
	"sort"

	"github.com/gerwim/recarto/internal/parse"
)

// Tree-sitter declarations nest or are disjoint. Sort once, outermost first
// at a shared start, and use the parent links as a stack. Graph assembly then
// needs no full-file scan per declaration, edge or binding.
type spanIndex struct {
	symbols       []parse.Symbol
	order, parent []int
}

func indexSpans(symbols []parse.Symbol) spanIndex {
	s := spanIndex{symbols: symbols, order: make([]int, len(symbols)), parent: make([]int, len(symbols))}
	for i := range symbols {
		s.order[i] = i
	}
	slices.SortFunc(s.order, func(i, j int) int {
		a, b := &symbols[i], &symbols[j]
		// The last coincident span wins a point lookup: keep the first
		// capture last. They are siblings, never each other's parents.
		return cmp.Or(cmp.Compare(a.StartByte, b.StartByte), cmp.Compare(b.EndByte, a.EndByte), cmp.Compare(j, i))
	})
	p := -1
	for _, i := range s.order {
		child := &symbols[i]
		for p >= 0 {
			outer := &symbols[p]
			if child.EndByte <= outer.EndByte && (child.StartByte != outer.StartByte || child.EndByte != outer.EndByte) {
				break
			}
			p = s.parent[p]
		}
		s.parent[i] = p
		p = i
	}
	return s
}

// enclosing starts at the last declaration opened at b or earlier. When it
// already ended, only its ancestors can still enclose b. Spans are half-open.
func (s spanIndex) enclosing(b uint) int {
	pos := sort.Search(len(s.order), func(i int) bool { return s.symbols[s.order[i]].StartByte > b })
	if pos == 0 {
		return -1
	}
	i := s.order[pos-1]
	for i >= 0 && b >= s.symbols[i].EndByte {
		i = s.parent[i]
	}
	return i
}
