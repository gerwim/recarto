package retrieval

import (
	"slices"
	"strings"

	"github.com/gerwim/recarto/internal/graph"
)

// Origin keeps competing results distinct from supporting evidence.
type Origin uint8

const (
	Ranked      Origin = iota
	Subject            // unambiguous, explicitly named definition
	Callee             // unique target of a visible call in the subject
	Member             // another declaration under the same indexed parent
	Operation          // process leader or an independent part of the same question
	Alternative        // another implementation ranked for the same process
)

// Candidate retains the verified version and its connection to the subject.
type Candidate struct {
	Origin        Origin
	Name          string
	QualifiedName string
	Path          string
	Definition    graph.SourceDefinition
	FromLead      []Call // sites in the leading definition calling this candidate
	ToLead        []Call // sites in this candidate calling the leading definition
}

// Call is a unique, resolved edge between a candidate and the leader.
type Call = graph.MatchedCall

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
	complete  bool
	nested    bool // extracted from inside a larger outer control statement
	finalizer bool // eligible only with an implementation called in this clause
	reused    bool
	phrase    bool
	cost      int
}

type alternatives struct {
	source      Candidate
	name, scope coverage
	options     []option
}

type selection struct {
	preferRank  bool
	reused      bool
	topLevel    bool
	passages    []Passage
	score, cost int
}

// Prefer a window that shows both occurrences of a relevant name
// across controls, then a complete top-level statement over a nested
// sub-statement, then the cheaper representation of the same facts.
// Exact ties keep the first in stable candidate and source order.
func (s *selection) consider(score, cost int, a option, b *option) {
	reused := a.reused || b != nil && b.reused
	topLevel := !a.nested && (b == nil || !b.nested)
	if score < s.score || score == s.score && s.reused && !reused {
		return
	}
	// Price or nesting breaks ties between representations of a process step.
	// An unrelated, shorter implementation must not win on price alone.
	if s.preferRank && score == s.score && s.reused == reused && len(s.passages) > 0 &&
		(a.Index != s.passages[0].Index || b != nil && len(s.passages) > 1 && b.Index != s.passages[1].Index) {
		return
	}
	if score == s.score && s.reused == reused && s.topLevel && !topLevel {
		return
	}
	if score == s.score && s.reused == reused && s.topLevel == topLevel && cost >= s.cost {
		return
	}
	s.score, s.cost, s.reused, s.topLevel = score, cost, reused, topLevel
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
	// Match action names with the same vocabulary as graph search.
	// Within source require stronger evidence. A derived word in a
	// comment or a local variable alone cannot establish the operation.
	names := matcher{q, make(map[string]coverage)}
	m := names
	if q.explain {
		m.explain = false
		m.cache = make(map[string]coverage)
	}
	groups := make([]alternatives, len(candidates))
	process := len(candidates) > 0 && candidates[0].Origin == Operation
	// A ranked alternative can add independent evidence when the
	// search found no link. It cannot displace a call or its target.
	allowAlternatives := process && !slices.ContainsFunc(candidates, Candidate.connected)
	subjects := 0
	nestedCap := capacity
	if len(candidates) > 1 && candidates[0].Origin != Subject {
		reserve := 0
		for k := 1; k < min(5, len(candidates)); k++ {
			reserve += cost(Passage{Index: k})
		}
		if reserve < capacity {
			nestedCap = capacity - reserve
		}
	}
	for i, c := range candidates {
		if c.Origin == Alternative && !allowAlternatives {
			c.Origin = Ranked
		}
		if c.Origin == Subject {
			subjects++
		}
		name := names.match(c.Name)
		all := m.options(i, c, name, capacity, candidates)
		for j := range all {
			// A full declaration with no statement boundaries contains
			// its own name. Search already credited that spelling.
			if process && len(c.Definition.Statements) == 0 {
				all[j].coverage &^= name
			}
			all[j].cost = cost(all[j].Passage)
		}
		kept := slices.DeleteFunc(all, func(o option) bool { return o.cost > capacity })
		var topMasks []coverage
		for _, o := range kept {
			if !o.nested {
				topMasks = append(topMasks, o.coverage)
			}
		}
		if len(topMasks) > 0 {
			kept = slices.DeleteFunc(kept, func(o option) bool {
				return o.nested && slices.ContainsFunc(topMasks, func(m coverage) bool {
					return m&o.coverage == o.coverage
				})
			})
		}
		groups[i] = alternatives{
			source: c, name: name, scope: names.match(c.QualifiedName),
			options: kept,
		}
	}
	anchor := -1
	if process {
		anchor = processAnchor(groups)
	}
	// A single matching word in a fragment is a weak reason to commit
	// to one operation. Let another independently supported implementation
	// compete when neither a name nor a complete leading body fits, or
	// when a complete operation strictly refines an oversized lead's name.
	leadComplete := anchor == 0 && slices.ContainsFunc(groups[0].options, func(o option) bool { return o.complete })
	weakLead := anchor == 0 && allowAlternatives && groups[0].name == 0 &&
		!slices.ContainsFunc(groups[0].options, func(o option) bool {
			return o.complete || o.coverage.count() >= 2
		})
	skipSecondary := len(groups) > 1 && subjects == 0 &&
		!graph.IsSecondaryLibraryPath(groups[0].source.Path, q.task) &&
		slices.ContainsFunc(groups, func(g alternatives) bool {
			return !graph.IsSecondaryLibraryPath(g.source.Path, q.task) &&
				slices.ContainsFunc(g.options, func(o option) bool { return !o.finalizer })
		})
	best := selection{preferRank: process}
	delegation := len(candidates) == 2 && delegates(candidates[0].Definition)
	for i, group := range groups {
		if subjects > 0 && group.source.Origin != Subject {
			continue
		}
		if skipSecondary && graph.IsSecondaryLibraryPath(group.source.Path, q.task) {
			continue
		}
		// Inferred evidence can use spare capacity. It must not trade
		// away a fitting named body for the call alone. Two explicitly
		// requested subjects can still share space through excerpts.
		protect := subjects == 1 && slices.ContainsFunc(group.options, func(o option) bool { return o.complete })
		specificComplete := anchor == 0 && !leadComplete &&
			(group.source.Origin == Operation || allowAlternatives && group.source.Origin == Alternative) &&
			group.name&^groups[0].name != 0 && groups[0].name&^group.name == 0
		competes := weakLead && group.source.Origin == Alternative
		for _, primary := range group.options {
			// A requested number can still establish that a lower match
			// contains the decisive source.
			if anchor >= 0 && i != anchor && !competes && !(specificComplete && primary.complete) && !primary.finalizer && primary.coverage&q.numbers == 0 {
				continue
			}
			if protect && !primary.complete {
				continue
			}
			m.comparePrimary(&best, primary, &group, groups[i+1:], capacity, nestedCap, delegation)
		}
	}
	// A single fragment of a long operation can show just one of
	// several handlers for the same key. If the query names the key,
	// prefer the full sequence from the chosen definition when it fits.
	if len(best.passages) == 1 && best.passages[0].Index == 0 && best.passages[0].Excerpt &&
		len(q.constants) != 0 && !slices.ContainsFunc(candidates, Candidate.connected) {
		if p, ok := q.dispatch(groups[0], capacity); ok && cost(p) <= capacity {
			best.passages[0] = p
		}
	}
	return best.passages
}

// Keep the evidence tied to the ranked operation. When no complete
// statement from it fits, prefer a requested operation connected by a
// direct call, then another independently supported step.
func processAnchor(groups []alternatives) int {
	if slices.ContainsFunc(groups[0].options, func(o option) bool { return !o.finalizer }) {
		return 0
	}
	best := -1
	for i := 1; i < len(groups); i++ {
		g := &groups[i]
		if len(g.options) == 0 || g.name&^groups[0].name == 0 {
			continue
		}
		if g.source.connected() {
			return i
		}
		if best < 0 && g.source.Origin == Operation {
			best = i
		}
	}
	return best
}

func (c Candidate) connected() bool { return len(c.FromLead) > 0 || len(c.ToLead) > 0 }

// Companion supplies one navigation target. A location never asserts a
// call or adds another source to the scope of memory recall.
func (q Query) Companion(candidates []Candidate, chosen []Passage) int {
	if len(chosen) == 0 || len(candidates) < 2 || candidates[0].Origin != Operation {
		return -1
	}
	if i := chosen[0].Index; i != 0 {
		c := candidates[i]
		if candidates[0].Definition.Text != "" && (c.Origin == Operation || c.connected()) {
			return 0
		}
		return -1
	}
	m := matcher{q, make(map[string]coverage)}
	lead := m.match(candidates[0].Name)
	if len(chosen) == 2 {
		// A smaller implementation may have fit in place of a more
		// relevant step. Keep the higher-ranked location only when
		// both independently support the same requested action.
		j := chosen[1].Index
		if candidates[j].Origin != Operation {
			return -1
		}
		action := m.match(candidates[j].Name) &^ lead
		for i := 1; i < j; i++ {
			c := candidates[i]
			if c.Origin == Operation && c.Definition.Text != "" && m.match(c.Name)&action != 0 {
				return i
			}
		}
		return -1
	}
	for i, c := range candidates {
		if i == 0 || c.Definition.Text == "" {
			continue
		}
		linked := c.Origin == Ranked && c.connected()
		if c.Origin == Operation || linked && m.match(c.Name)&^lead != 0 {
			return i
		}
	}
	return -1
}

// Preserve the retrieval leader against a lone incidental word.
// Two additional words or a distinct literal can displace it.
func (q Query) primaryScore(a option, group *alternatives) int {
	words := a.coverage
	if a.complete && (group.source.Origin == Ranked || group.source.Origin == Operation || group.source.Origin == Alternative) {
		// A complete step can implement an action named only by the
		// declaration. Count each distinct term in the union.
		words |= group.name
	}
	score := 1 + q.primarySupport(a, group, words)
	if a.Index == 0 {
		score += 5
	}
	if a.complete {
		score += 2
	}
	if a.phrase {
		// Give an intact phrase the weight of two additional words.
		score += 8
	}
	return score
}

func (q Query) primarySupport(a option, group *alternatives, words coverage) int {
	support := q.support(words)
	if !a.complete || group.source.Origin != Ranked {
		return 4 * support
	}
	d := group.source.Definition
	if a.StartByte < d.StartByte {
		// This variant includes a comment because the executable code
		// matched nothing. Cap its contribution at one direct term.
		return min(4, support)
	}
	if len(d.Statements) == 0 {
		return 4 * support
	}
	// The enclosing type can distinguish identically named operations.
	// Keep it secondary to the code, even for long qualified names.
	credit := 4*support + 3*min(2, q.support(group.scope&^words))
	// Search and the body agree on the leading action. Keep that
	// advantage for prose, leaving numeric decisions to the statements.
	if a.Index == 0 && !q.HasNumber() && group.name&a.coverage != 0 {
		credit += 4
	}
	return credit
}

// Compare a passage on its own and, for the process leader or a named
// subject, with each affordable source of complementary evidence.
func (m matcher) comparePrimary(best *selection, a option, group *alternatives, rest []alternatives, capacity, nestedCap int, delegation bool) {
	q := m.Query
	explain := a.Index == 0 && group.source.Origin == Operation
	score := q.primaryScore(a, group)
	var actions coverage
	if explain {
		// Prefer a window that shows how two matches interact. Record
		// which requested steps have an actual call inside that window.
		var visible bool
		for i := range rest {
			g := &rest[i]
			if _, ok := g.source.CallFrom(a.Passage); ok && g.source.Definition.Text != "" {
				visible = true
				actions |= g.name &^ group.name
			}
		}
		if visible {
			score++
		}
	}
	if !a.finalizer {
		best.consider(score, a.cost, a, nil)
	}
	if !explain && group.source.Origin != Subject {
		return
	}
	for i := range rest {
		other := &rest[i]
		site := m.callEvidence(a.Passage, other.source)
		for _, b := range other.options {
			if a.cost+b.cost > capacity || (a.nested || b.nested) && a.cost+b.cost > nestedCap {
				continue
			}
			// A secondary helper must not displace a requested step
			// just because its body is smaller. Companion can retain
			// the step's location when the implementation won't fit.
			if actions != 0 && other.source.Origin == Ranked && other.name&actions == 0 && b.coverage&q.numbers == 0 {
				continue
			}
			gain := q.complement(a, b, group.name, other, delegation, site)
			if gain > 0 {
				best.consider(score+gain, a.cost+b.cost, a, &b)
			}
		}
	}
}

// Contains checks both byte offset and line. A line alone cannot distinguish adjacent expressions.
func (p Passage) Contains(site Call) bool {
	return p.StartLine <= site.Line && site.Line <= p.EndLine &&
		p.StartByte <= site.StartByte && site.StartByte < p.StartByte+len(p.Text)
}

// CallFrom requires the observed call inside the delivered lead passage.
func (c Candidate) CallFrom(lead Passage) (Call, bool) {
	if lead.Index == 0 {
		for _, site := range c.FromLead {
			if lead.Contains(site) {
				return site, true
			}
		}
	}
	return Call{}, false
}

// Connection returns a site only when the caller's delivered bytes contain
// the call. Reverse means the supporting passage calls the leader.
func (c Candidate) Connection(lead, other Passage) (site Call, reverse, ok bool) {
	if lead.Index != 0 || other.Index == 0 {
		return Call{}, false, false
	}
	if site, ok := c.CallFrom(lead); ok {
		return site, false, true
	}
	for _, site := range c.ToLead {
		if other.Contains(site) {
			return site, true, true
		}
	}
	return Call{}, false, false
}

// A short wrapper may be entirely explained by the operation it
// delegates to. Other functions need corroboration from the question.
func delegates(d graph.SourceDefinition) bool {
	s := d.Statements
	return len(s) == 1 || len(s) == 2 && s[1].FollowsGuard
}

// Use the words immediately before a visible call, e.g. an assignment
// target. A caller can name the requested quantity more precisely than
// the generic helper that computes it. Never credit a hidden call.
type callEvidence struct {
	words coverage
	sites int
}

func (m matcher) callEvidence(lead Passage, c Candidate) callEvidence {
	var evidence callEvidence
	if c.Origin != Callee || lead.Index != 0 {
		return evidence
	}
	for _, site := range c.FromLead {
		if !lead.Contains(site) {
			continue
		}
		evidence.sites++
		evidence.words |= m.callPrefix(lead, site)
	}
	return evidence
}

// The caller has already checked that the passage contains this site.
func (m matcher) callPrefix(lead Passage, site Call) coverage {
	before := lead.Text[:site.StartByte-lead.StartByte]
	// Skip a long line, including minified code, instead of matching
	// the middle of a token or crediting a distant statement.
	const maxPrefix = 256
	before = before[max(0, len(before)-maxPrefix-1):]
	prefix := before[strings.LastIndexByte(before, '\n')+1:]
	if len(prefix) <= maxPrefix {
		return m.match(prefix)
	}
	return 0
}

// A callee can explain an operation already named at its call site even
// when the implementation uses different terminology. For a sibling we
// require both a named operation and additional evidence in its body.
func (q Query) complement(a, b option, leadName coverage, other *alternatives, delegation bool, site callEvidence) int {
	_, reverse, linked := other.source.Connection(a.Passage, b.Passage)
	if a.finalizer && (!linked || reverse) {
		return 0
	}
	operation := other.name & a.coverage
	extra := b.coverage &^ a.coverage
	var support int
	switch other.source.Origin {
	case Ranked:
		// Credit an action named at the call site and confirmed in
		// the supporting code. A fragment that only repeats context
		// cannot justify a pair.
		confirmed := operation & b.coverage &^ leadName
		if !linked || !b.complete && confirmed == 0 && extra == 0 {
			return 0
		}
		if confirmed != 0 {
			// A visible call and its implementation establish the
			// requested operation even if only part of its name recurs.
			// Break ties with independently ranked steps in its favor.
			return 1 + max(1+q.support(b.coverage), 4*q.support(operation&^leadName))
		}
		return 1 + q.support(b.coverage)
	case Alternative:
		// Require two named implementations with a common topic. A
		// two-term question leaves room for just one shared term. The
		// second body itself must establish something new.
		primary := a.coverage | leadName
		shared := (b.coverage | other.name) & primary
		contribution := b.coverage &^ primary
		if leadName == 0 || other.name == 0 || contribution == 0 || shared.count() < min(2, len(q.residual)-1) {
			return 0
		}
		// Count new terms twice and corroborating terms once.
		gain := q.support(contribution) + q.support(b.coverage)
		if b.complete {
			gain++
		}
		return gain
	case Subject:
		support = q.support(extra)
	case Operation:
		// A complete body can establish the second operation even
		// when its action is only named by the declaration.
		// Avoid shortening the lead just to repeat the same named
		// action somewhere else without showing a call or a new term.
		if extra == 0 && (!b.complete || !linked && leadName != 0 && other.name == leadName) {
			return 0
		}
		support = 1 + q.support(extra)
	case Callee:
		// A complete helper used repeatedly in the selected code can
		// clarify a fact already named at its call sites.
		repeated := b.complete && site.sites > 1 && b.coverage&site.words != 0
		if !linked || operation == 0 && extra == 0 && !delegation && !repeated {
			return 0
		}
		support = 1 + q.support(b.coverage|operation)
	case Member:
		if operation == 0 || extra == 0 || a.coverage&b.coverage == 0 {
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
	if linked && (other.source.Origin == Operation || site.words != 0) {
		gain++ // break ties between independently supported steps
	}
	return gain
}
