package retrieval

import (
	"regexp"
	"slices"
	"strings"
)

// Only compare complete, simple invocation statements. The operation and
// any leading arguments must agree verbatim. This is a source-selection
// cue, never a resolved call or an inference about execution order.
var dispatchCall = regexp.MustCompile(`^([[:alnum:]_.$:!]+\([ \t]*(?:[[:alnum:]_.]+[ \t]*,[ \t]*)*)([A-Z][A-Z_0-9]+)[ \t]*,[ \t]*([[:alnum:]_.]+)[ \t]*\);?$`)

// A series of calls may give one key two handlers and reuse one of
// those handlers for another key. Preserve the alternatives together.
// Require a single group containing every constant named in the question.
func (q Query) dispatch(lead alternatives, capacity int) (Passage, bool) {
	if len(q.constants) == 0 || q.HasNumber() || lead.source.Origin != Ranked && lead.source.Origin != Operation ||
		slices.ContainsFunc(lead.options, func(o option) bool { return o.complete }) {
		return Passage{}, false
	}
	d := lead.source.Definition
	const prefix, key, handler = 1, 2, 3 // capture groups in dispatchCall
	first, last := -1, -1
	var prev []string
	var keys []string
	var start int
	var different bool
	for i, s := range d.Statements {
		var row []string
		if !s.Control && !s.FollowsGuard && s.End-s.Start <= 256 {
			row = dispatchCall.FindStringSubmatch(d.Text[s.Start:s.End])
		}
		if row == nil {
			prev = nil
			continue
		}
		if prev != nil {
			gap := d.Text[d.Statements[i-1].End:s.Start]
			if strings.TrimSpace(gap) != "" || strings.Count(gap, "\n") > 1 {
				prev = nil
			}
		}
		if prev == nil || prev[prefix] != row[prefix] || prev[key] != row[key] && prev[handler] != row[handler] {
			start = i
			keys = keys[:0]
			different = false
		} else if prev[key] == row[key] && prev[handler] != row[handler] {
			different = true
		}
		keys = append(keys, row[key])
		prev = row
		if !different || slices.ContainsFunc(q.constants, func(k string) bool { return !slices.Contains(keys, k) }) {
			continue
		}
		if first >= 0 && first != start || s.End-d.Statements[start].Start > capacity {
			return Passage{}, false
		}
		first, last = start, i
	}
	if first < 0 {
		return Passage{}, false
	}
	beg, end := d.Statements[first], d.Statements[last]
	text := d.Text[beg.Start:end.End]
	return Passage{Text: text, StartByte: d.StartByte + beg.Start, StartLine: beg.Line,
		EndLine: beg.Line + strings.Count(text, "\n"), Excerpt: true}, true
}
