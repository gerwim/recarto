package retrieval

import (
	"strings"

	"github.com/gerwim/recarto/internal/graph"
)

// WithInput keeps the source of a named input together with the control
// that uses it. Only extend a chosen excerpt, never change the definition.
// The caller checks the cost of the entire reply before keeping the edit.
func (q Query) WithInput(p Passage, d graph.SourceDefinition) Passage {
	if !p.Excerpt || len(q.residual) == 0 {
		return p
	}
	m := matcher{q, make(map[string]coverage)}
	start := p.StartByte - d.StartByte
	end := start + len(p.Text)
	if start < 0 || end > len(d.Text) || d.Text[start:end] != p.Text {
		return p
	}
	for i, s := range d.Statements {
		if i == 0 || s.Input == "" || !s.Control {
			continue
		}
		prev := d.Statements[i-1]
		if s.Start != start && prev.End != end || m.match(s.Input) == 0 {
			continue
		}
		switch {
		case s.Start == start && !prev.FollowsGuard:
			p.StartLine = prev.Line
			p.StartByte = d.StartByte + prev.Start
			p.Text = d.Text[prev.Start:end]
			return p
		case prev.End == end && s.End-end <= 768:
			// Only spend space on the following decision if it supplies an
			// additional requested fact. A large loop needs a separate read.
			next := d.Text[s.Start:s.End]
			if m.match(next)&^m.match(p.Text) != 0 {
				p.Text = d.Text[start:s.End]
				p.EndLine = p.StartLine + strings.Count(p.Text, "\n")
				return p
			}
		}
	}
	return p
}
