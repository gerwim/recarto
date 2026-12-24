package retrieval

import (
	"strings"

	"github.com/gerwim/recarto/internal/graph"
)

// Continuation identifies one operation called from a statement about
// the requested detail. Focus retains the matching terms in the
// caller if the full definition leaves too little room for the callee.
type Continuation struct {
	Target graph.SearchResult
	Site   Call
	Focus  Passage
}

// Follow considers only calls visible in the selected source. Require an
// independent match in the calling statement, such as an assignment to
// the requested field. A word in a loop or conditional does not identify
// which operation inside it is relevant. Tied targets stay unresolved.
func (q Query) Follow(caller graph.SourceDefinition, shown Passage, sites []graph.CalleeSite) (Continuation, bool) {
	m := matcher{q, make(map[string]coverage)}
	details := q.details()
	at := -1
	supported := make([]coverage, len(caller.Statements))
	var best Continuation
	strength, tied := 0, false
	for i, stmt := range caller.Statements {
		offset := caller.StartByte + stmt.Start
		if offset < shown.StartByte || caller.StartByte+stmt.End > shown.StartByte+len(shown.Text) {
			continue
		}
		support := m.match(caller.Text[stmt.Start:stmt.End])
		if support == 0 {
			continue
		}
		supported[i] = support
		if stmt.Control {
			continue
		}
		site, ok := singleCall(sites, offset, caller.StartByte+stmt.End)
		if !ok {
			continue
		}
		target := site.Targets[0]
		score := q.support(support & details &^ m.match(target.Definition.Name))
		if score == 0 || score < strength {
			continue
		}
		if score == strength {
			tied = tied || best.Target.NodeID != target.Definition.NodeID
			continue
		}
		at = i
		best.Target = target.Definition
		best.Site = Call{StartByte: site.StartByte, Line: site.Line, Confidence: target.Confidence}
		strength, tied = score, false
	}
	if strength == 0 || tied || !shown.Contains(best.Site) {
		return Continuation{}, false
	}
	best.Focus = focusStatements(caller, shown, at, supported)
	return best, true
}

// Do not attribute a statement's evidence to one of several calls in it.
func singleCall(sites []graph.CalleeSite, start, end int) (graph.CalleeSite, bool) {
	var found graph.CalleeSite
	for _, site := range sites {
		if site.StartByte < start || site.StartByte >= end {
			continue
		}
		if len(site.Targets) != 1 || len(found.Targets) > 0 {
			return graph.CalleeSite{}, false
		}
		found = site
	}
	return found, len(found.Targets) == 1
}

func focusStatements(d graph.SourceDefinition, shown Passage, at int, supported []coverage) Passage {
	stmts := d.Statements
	// Keep the entire run around the call, including argument setup.
	// Repeating a value in a later result need not pull in the rest of a
	// long body. Retain any additional terms elsewhere in the passage.
	first, last := at, at
	for first > 0 && supported[first-1] != 0 {
		first--
	}
	for last+1 < len(stmts) && supported[last+1] != 0 {
		last++
	}
	var local, other coverage
	for i, mask := range supported {
		if first <= i && i <= last {
			local |= mask
		} else {
			other |= mask
		}
	}
	if other&^local != 0 {
		return shown
	}
	// Keep the guard that governs a fallthrough result and any
	// immediate check of the return value.
	if stmts[first].FollowsGuard && first > 0 {
		first--
	}
	if last+1 < len(stmts) && stmts[last+1].Control {
		last++
	}
	start, end := stmts[first].Start, stmts[last].End
	if d.StartByte+start < shown.StartByte || d.StartByte+end > shown.StartByte+len(shown.Text) {
		return shown
	}
	text := d.Text[start:end]
	return Passage{Index: shown.Index, StartByte: d.StartByte + start,
		StartLine: stmts[first].Line, EndLine: stmts[first].Line + strings.Count(text, "\n"),
		Text: text, Excerpt: true}
}

func (q Query) details() coverage {
	var details coverage
	for i, word := range q.residual {
		if len(word) > 1 {
			details |= 1 << i
		}
	}
	return details | q.numbers
}

// SupportingCall looks for an answer to a detail omitted by the selected
// source. Only consider complete callees of a visible expression. A helper
// outside the ranked set needs two new terms or a numeric condition.
func (q Query) SupportingCall(shown Passage, root Candidate, calls []Candidate) (int, Call, bool) {
	m := matcher{q, make(map[string]coverage)}
	m.explain = false
	details := q.details()
	covered := (m.match(root.Name) | m.match(shown.Text)) & details
	if covered == 0 {
		return 0, Call{}, false
	}
	var best int
	var site Call
	strength, tied := 0, false
	for i, c := range calls {
		var words coverage
		for _, span := range c.Definition.Statements {
			words |= m.match(c.Definition.Text[span.Start:span.End])
		}
		words &= details
		gain := q.support(words &^ covered)
		for _, s := range c.FromLead {
			if !shown.Contains(s) {
				continue
			}
			agreement := 0
			if c.Origin == Ranked {
				// Discount the target's name, which necessarily occurs
				// in the caller. Require agreement on three other terms
				// or a value bound by the visible statement. A use in a
				// conditional cannot tell us which branch applies.
				shared := words & covered &^ m.match(c.Name)
				agreement = q.support(shared)
				if directStatement(root.Definition, s) {
					agreement += 2 * q.support(shared&m.callPrefix(shown, s))
				}
			}
			if gain < 2 && agreement < 3 {
				continue
			}
			score := 2*gain + agreement
			if score > strength {
				best, site, strength, tied = i, s, score, false
			} else if score == strength && best != i {
				tied = true
			}
		}
	}
	return best, site, strength > 0 && !tied
}

func directStatement(d graph.SourceDefinition, site Call) bool {
	offset := site.StartByte - d.StartByte
	for _, stmt := range d.Statements {
		if stmt.Start <= offset && offset < stmt.End {
			return !stmt.Control
		}
	}
	return false
}
