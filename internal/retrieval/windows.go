package retrieval

import (
	"strings"

	"github.com/gerwim/recarto/internal/graph"
)

// A window can support a different pair even if it matches the same
// number of words. Keep distinct sets of terms and visible links until
// the pair comparison. The bit positions correspond to candidate IDs.
func statementLinks(candidates []Candidate) []uint64 {
	var links []uint64
	if len(candidates) < 2 || candidates[0].Origin != Subject {
		return nil
	}
	d := candidates[0].Definition
	for i, candidate := range candidates {
		for _, site := range candidate.Calls {
			if links == nil {
				links = make([]uint64, len(d.Statements))
			}
			offset := site.StartByte - d.StartByte
			for j, stmt := range d.Statements {
				if stmt.Start <= offset && offset < stmt.End {
					links[j] |= 1 << i
					break
				}
			}
		}
	}
	return links
}

func (m matcher) options(index int, def graph.SourceDefinition, limit int, links []uint64) []option {
	if def.Text == "" {
		return nil
	}
	var out []option
	offer := func(text string, offset, line int, excerpt, complete bool, support coverage) {
		if len(text) > limit || (excerpt && support == 0) {
			return
		}
		p := Passage{Index: index, StartByte: def.StartByte + offset, Text: text, StartLine: line, EndLine: line + strings.Count(text, "\n"), Excerpt: excerpt}
		out = append(out, option{Passage: p, coverage: support, complete: complete})
	}
	spans := def.Statements
	if len(spans) == 0 || len(m.residual) == 0 {
		if len(def.Text) <= limit {
			offer(def.Text, 0, def.StartLine, false, true, m.match(def.Text))
		}
		return out
	}
	support := make([]coverage, len(spans))
	var executable coverage
	for i, s := range spans {
		support[i] = m.match(def.Text[s.Start:s.End])
		executable |= support[i]
	}
	offer(def.Text, 0, def.StartLine, false, true, executable)
	// Only render one contiguous representative per distinct set of
	// facts. For unusually varied bodies fall back to grouping additional
	// windows by support count, bounding the amount of serialization.
	const maxVariants = 64
	type facts struct {
		words coverage
		calls uint64
	}
	type window struct {
		start, end, line int
		mask             coverage
		control          bool
	}
	seen := make(map[facts]int)
	var best, overflow []window
	for i, s := range spans {
		// A fallthrough return by itself can imply the opposite of a
		// preceding guard. Offer it only together with that condition.
		if s.FollowsGuard {
			continue
		}
		var key facts
		control := false
		for j := i; j < len(spans); j++ {
			end := spans[j].End
			if end-s.Start > limit {
				break
			}
			before, hadControl := key, control
			key.words |= support[j]
			if links != nil {
				key.calls |= links[j]
			}
			control = control || spans[j].Control && support[j] != 0
			if i == 0 && j == len(spans)-1 {
				offer(def.Text[s.Start:end], s.Start, s.Line, true, true, key.words)
				continue
			}
			// Extending the same window with no new evidence can only
			// increase its encoded cost.
			if key.words == 0 || key == before && hadControl == control {
				continue
			}
			var w *window
			if k, ok := seen[key]; ok {
				w = &best[k]
			} else if len(best) < maxVariants {
				seen[key] = len(best)
				best = append(best, window{})
				w = &best[len(best)-1]
			} else {
				if overflow == nil {
					overflow = make([]window, len(m.residual)+m.numbers.count()+1)
				}
				w = &overflow[m.support(key.words)]
			}
			if w.mask == 0 || control && !w.control || control == w.control && end-s.Start < w.end-w.start {
				*w = window{s.Start, end, s.Line, key.words, control}
			}
		}
	}
	for _, w := range append(best, overflow...) {
		if w.mask != 0 {
			offer(def.Text[w.start:w.end], w.start, w.line, true, false, w.mask)
		}
	}
	return out
}
