package retrieval

import (
	"slices"

	"github.com/gerwim/recarto/internal/graph"
)

// Origin keeps competing results distinct from supporting evidence.
type Origin uint8

const (
	Ranked  Origin = iota
	Subject        // unambiguous, explicitly named definition
	Callee         // unique target of a visible call in the subject
	Member         // another declaration under the same indexed parent
)

// Candidate retains the verified version and its connection to the subject.
type Candidate struct {
	Origin     Origin
	Name       string
	Definition graph.SourceDefinition
	Calls      []Call
}

// Call is a unique, resolved outgoing edge from the first candidate.
type Call struct {
	Line, StartByte int
	Confidence      string
}

// Passage indexes its candidate so callers can retain the original
// repository, identity and version. Both lines are absolute and inclusive.
type Passage struct {
	StartByte          int
	Index              int
	Text               string
	StartLine, EndLine int
	Excerpt            bool
}

type option struct {
	Passage
	coverage coverage
	// A full declaration or its entire executable body is preferable
	// to an equally relevant fragment with missing context.
	complete bool
	cost     int
}

type alternatives struct {
	source  Candidate
	name    coverage
	options []option
}

type selection struct {
	passages    []Passage
	score, cost int
}

// Selection prefers a cheaper representation of the same evidence.
// Exact ties keep the first in stable candidate and source order.
func (s *selection) consider(score, cost int, a option, b *option) {
	if score < s.score || score == s.score && cost >= s.cost {
		return
	}
	s.score, s.cost = score, cost
	s.passages = append(s.passages[:0], a.Passage)
	if b != nil {
		s.passages = append(s.passages, b.Passage)
	}
}

// Select returns one passage or a complementary pair. Cost includes the
// caller's exact metadata, quoting and separators. Capacity has already
// reserved the response envelope. Alternatives from one definition are
// mutually exclusive.
func Select(q Query, candidates []Candidate, capacity int, cost func(Passage) int) []Passage {
	if capacity <= 0 {
		return nil
	}
	m := matcher{q, make(map[string]coverage)}
	groups := make([]alternatives, len(candidates))
	links := statementLinks(candidates)
	subjects := 0
	for i, c := range candidates {
		if c.Origin == Subject {
			subjects++
		}
		all := m.options(i, c.Definition, capacity, links)
		for j := range all {
			all[j].cost = cost(all[j].Passage)
		}
		groups[i] = alternatives{
			source: c, name: m.match(c.Name),
			options: slices.DeleteFunc(all, func(o option) bool { return o.cost > capacity }),
		}
		links = nil // all one-hop links originate in the first definition
	}
	var best selection
	delegation := len(candidates) == 2 && delegates(candidates[0].Definition)
	for i, group := range groups {
		if subjects > 0 && group.source.Origin != Subject {
			continue
		}
		// Inferred evidence can use spare capacity. It must not trade
		// away a fitting named body for the call alone. Two explicitly
		// requested subjects can still share space through excerpts.
		protect := subjects == 1 && slices.ContainsFunc(group.options, func(o option) bool { return o.complete })
		for _, primary := range group.options {
			if protect && !primary.complete {
				continue
			}
			score := q.primaryScore(primary)
			best.consider(score, primary.cost, primary, nil)
			if subjects > 0 {
				q.comparePairs(&best, primary, score, groups[i+1:], capacity, delegation)
			}
		}
	}
	return best.passages
}

// Preserve the retrieval leader against a lone incidental word.
// Two additional words or a distinct literal can displace it.
func (q Query) primaryScore(a option) int {
	score := 1 + 4*q.support(a.coverage)
	if a.Index == 0 {
		score += 5
	}
	if a.complete {
		score += 2
	}
	return score
}

// Ranked guesses are alternatives. A pair needs an explicit subject and
// another subject or a resolved relation. Check each link once per group.
func (q Query) comparePairs(best *selection, a option, score int, rest []alternatives, capacity int, delegation bool) {
	for _, group := range rest {
		switch group.source.Origin {
		case Ranked:
			continue
		case Callee:
			if _, ok := group.source.CallIn(a.Passage); !ok {
				continue
			}
		}
		operation := group.name & a.coverage
		for _, b := range group.options {
			if a.cost+b.cost > capacity {
				continue
			}
			if gain := q.complement(a.coverage, b, group.source.Origin, operation, delegation); gain > 0 {
				best.consider(score+gain, a.cost+b.cost, a, &b)
			}
		}
	}
}

// CallIn returns a site only when the caller's delivered bytes contain
// the call. Line equality alone isn't enough for adjacent expressions.
func (c Candidate) CallIn(p Passage) (Call, bool) {
	if p.Index == 0 {
		for _, site := range c.Calls {
			if p.StartByte <= site.StartByte && site.StartByte < p.StartByte+len(p.Text) {
				return site, true
			}
		}
	}
	return Call{}, false
}

// A short wrapper may be entirely explained by the operation it
// delegates to. Other functions need corroboration from the question.
func delegates(d graph.SourceDefinition) bool {
	s := d.Statements
	return len(s) == 1 || len(s) == 2 && s[1].FollowsGuard
}

// A callee can explain an operation already named at its call site even
// when the implementation uses different terminology. For a sibling we
// require both a named operation and additional evidence in its body.
func (q Query) complement(primary coverage, b option, origin Origin, operation coverage, delegation bool) int {
	extra := b.coverage &^ primary
	var support int
	switch origin {
	case Subject:
		support = q.support(extra)
	case Callee:
		if operation == 0 && extra == 0 && !delegation {
			return 0
		}
		support = 1 + q.support(b.coverage|operation)
	case Member:
		if operation == 0 || extra == 0 || primary&b.coverage == 0 {
			return 0
		}
		support = q.support(b.coverage)
	default:
		return 0
	}
	// Reward an established connection, and prefer complete supporting
	// bodies when they fit without giving up stronger primary evidence.
	gain := 4*max(2, support) - 5
	if b.complete {
		gain++
	}
	return gain
}
