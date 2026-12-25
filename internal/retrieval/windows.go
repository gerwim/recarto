package retrieval

import (
	"strings"
	"unicode"

	"github.com/gerwim/recarto/internal/graph"
	"github.com/gerwim/recarto/internal/terms"
)

// A window can support a different pair even if it matches the same
// number of words. Keep distinct sets of terms and visible links until
// the pair comparison. The bit positions correspond to candidate IDs.
func statementLinks(index int, candidates []Candidate, spans []graph.StatementSpan) []uint64 {
	var links []uint64
	if len(spans) == 0 || len(candidates) < 2 || candidates[0].Origin != Subject && candidates[0].Origin != Operation {
		return nil
	}
	d := candidates[index].Definition
	add := func(target int, site Call) {
		offset := site.StartByte - d.StartByte
		for j, stmt := range spans {
			if stmt.Start <= offset && offset < stmt.End {
				if links == nil {
					links = make([]uint64, len(spans))
				}
				links[j] |= 1 << target
				break
			}
		}
	}
	if index == 0 {
		for i, candidate := range candidates {
			for _, site := range candidate.FromLead {
				add(i, site)
			}
		}
	} else {
		for _, site := range candidates[index].ToLead {
			add(0, site)
		}
	}
	return links
}

type windowFacts struct {
	words  coverage
	calls  uint64
	reused bool
	phrase bool
}

type spanWindow struct {
	start, end, line        int
	mask                    coverage
	control, reused, phrase bool
}

type windowSet struct {
	seen        map[windowFacts]int
	best        []spanWindow
	overflow    []spanWindow
	maxVariants int
}

// EndLine returns the inclusive 1-based end line of text starting at startLine,
// ignoring a single trailing line terminator.
func EndLine(startLine int, text string) int {
	text = strings.TrimSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\r")
	return startLine + strings.Count(text, "\n")
}

func (m matcher) options(index int, c Candidate, name coverage, limit int, candidates []Candidate) []option {
	def := c.Definition
	if def.Text == "" {
		return nil
	}
	var out []option
	offer := func(text string, offset, line int, excerpt bool, o option) {
		if len(text) > limit || (excerpt && o.coverage == 0) {
			return
		}
		o.Passage = Passage{Index: index, StartByte: def.StartByte + offset, Text: text, StartLine: line, EndLine: EndLine(line, text), Excerpt: excerpt}
		out = append(out, o)
	}
	spans := def.Statements
	if len(spans) == 0 || len(m.residual) == 0 {
		if len(def.Text) > limit {
			return nil
		}
		body := m.match(def.Text)
		offer(def.Text, 0, def.StartLine, false, option{complete: true, coverage: body})
		// A type can state a constraint directly above its declaration.
		// Keep the full code. Offer its comment too only if it names the
		// subject and adds useful context beyond the declaration.
		doc := def.Documentation
		if c.Origin == Operation && doc != "" && len(doc)+len(def.Text) <= limit {
			words := m.match(doc)
			if name&words != 0 && (words&^name).count() >= 2 && words&^(name|body) != 0 {
				offer(doc+def.Text, -len(doc), def.StartLine-strings.Count(doc, "\n"), false, option{complete: true, coverage: words | body})
			}
		}
		return out
	}
	topSet := windowSet{seen: make(map[windowFacts]int), maxVariants: 64}
	executable, hasPhrase := m.collectWindows(index, c, spans, limit, candidates, false, true, &topSet, offer)
	fullCoverage := executable
	if executable != 0 {
		fullCoverage |= m.match(def.Text[spans[0].Start:spans[len(spans)-1].End])
	}
	offer(def.Text, 0, def.StartLine, false, option{complete: true, coverage: fullCoverage, phrase: hasPhrase})
	// A short implementation can use none of the question's words
	// while its adjacent contract explains the exact behavior. Only
	// include that comment together with the whole leading definition.
	doc := def.Documentation
	if index == 0 && (c.Origin == Ranked || c.Origin == Operation) && executable|name == 0 &&
		doc != "" && len(doc)+len(def.Text) <= limit {
		if words := m.match(doc); words.count() >= 2 {
			offer(doc+def.Text, -len(doc), def.StartLine-strings.Count(doc, "\n"), false, option{complete: true, coverage: words | executable})
		}
	}
	for _, w := range append(topSet.best, topSet.overflow...) {
		if w.mask != 0 {
			offer(def.Text[w.start:w.end], w.start, w.line, true, option{coverage: w.mask, reused: w.reused, phrase: w.phrase})
		}
	}
	// Collect inner blocks separately so a complete top-level statement
	// is never discarded before exact JSON budgeting, while oversized
	// loops, switches, and branches still offer self-contained windows.
	var subSet windowSet
	var walkNested func(list []graph.StatementSpan, parentConditional bool)
	walkNested = func(list []graph.StatementSpan, parentConditional bool) {
		for _, s := range list {
			for _, g := range s.Blocks {
				if subSet.seen == nil {
					subSet = windowSet{seen: make(map[windowFacts]int), maxVariants: 32}
				}
				cond := parentConditional || g.Conditional
				m.collectWindows(index, c, g.Spans, limit, candidates, cond, false, &subSet, offer)
				walkNested(g.Spans, cond)
			}
		}
	}
	walkNested(spans, false)
	for _, w := range append(subSet.best, subSet.overflow...) {
		if w.mask != 0 {
			offer(def.Text[w.start:w.end], w.start, w.line, true, option{coverage: w.mask, nested: true, reused: w.reused, phrase: w.phrase})
		}
	}
	return out
}

func (m matcher) collectWindows(index int, c Candidate, spans []graph.StatementSpan, limit int, candidates []Candidate,
	conditional, topLevel bool, set *windowSet, offer func(string, int, int, bool, option)) (coverage, bool) {
	def := c.Definition
	links := statementLinks(index, candidates, spans)
	support := make([]coverage, len(spans))
	var executable coverage
	var last map[string]int
	repeats := make([]int, len(spans))
	var phrases []bool
	for i, s := range spans {
		text := def.Text[s.Start:s.End]
		support[i] = m.match(text)
		// The entire try statement may crowd out the implementation of
		// a call in its cleanup. Keep the finally keyword and all guards.
		if topLevel && index == 0 && links != nil && links[i] != 0 && s.FinallyStart > s.Start && s.FinallyStart < s.End {
			section := def.Text[s.FinallyStart:s.End]
			line := s.Line + strings.Count(def.Text[s.Start:s.FinallyStart], "\n")
			offer(section, s.FinallyStart, line, true, option{coverage: m.match(section), finalizer: true})
		}
		executable |= support[i]
		// Different branches can use the same identifiers. Preserve
		// the one containing the condition as the user described it
		// even when a shorter branch would otherwise stand in for it.
		if index == 0 && c.Origin == Operation && len(text) <= limit && support[i].count() >= 2 && m.phrases.Match(text) {
			if phrases == nil {
				phrases = make([]bool, len(spans))
			}
			phrases[i] = true
		}
		if s.Control && support[i].count() >= 2 && s.End-s.Start <= limit {
			if last == nil {
				last = make(map[string]int)
			}
			repeats[i] = m.previousControl(last, i+1, text)
		}
	}
	for i, s := range spans {
		// A fallthrough return by itself can imply the opposite of a
		// preceding guard. Offer it only together with that condition.
		if s.FollowsGuard {
			continue
		}
		var key windowFacts
		control, anyControl := false, false
		for j := i; j < len(spans); j++ {
			end := spans[j].End
			if end-s.Start > limit {
				break
			}
			before, hadControl := key, control
			key.words |= support[j]
			key.reused = key.reused || repeats[j] > i
			key.phrase = key.phrase || phrases != nil && phrases[j]
			if links != nil {
				key.calls |= links[j]
			}
			anyControl = anyControl || spans[j].Control
			control = control || spans[j].Control && support[j] != 0
			if topLevel && i == 0 && j == len(spans)-1 {
				offer(def.Text[s.Start:end], s.Start, s.Line, true, option{complete: true, coverage: key.words, phrase: key.phrase})
				continue
			}
			// Inside a conditional branch, never lift bare statements
			// or exits without at least one self-headed inner control.
			if conditional && !anyControl {
				continue
			}
			// Extending the same window with no new evidence can only
			// increase its encoded cost.
			if key.words == 0 || key == before && hadControl == control {
				continue
			}
			var w *spanWindow
			if k, ok := set.seen[key]; ok {
				w = &set.best[k]
			} else if len(set.best) < set.maxVariants {
				set.seen[key] = len(set.best)
				set.best = append(set.best, spanWindow{})
				w = &set.best[len(set.best)-1]
			} else {
				if set.overflow == nil {
					set.overflow = make([]spanWindow, len(m.residual)+m.numbers.count()+1)
				}
				w = &set.overflow[m.support(key.words)]
			}
			if w.mask == 0 || control && !w.control || control == w.control && end-s.Start < w.end-w.start {
				*w = spanWindow{s.Start, end, s.Line, key.words, control, key.reused, key.phrase}
			}
		}
	}
	return executable, phrases != nil
}

// A branch can choose a value that the next loop or branch uses.
// Repeating the same spelling with two query terms is evidence for
// keeping both, without assuming the identifier resolves to a binding.
func (m matcher) previousControl(last map[string]int, current int, text string) int {
	previous := 0
	remember := func(name string) {
		if name == "" || len(name) > 128 || last[name] == current || m.match(name).count() < 2 {
			return
		}
		// Single identifiers can carry a useful phrase within a longer
		// name. Joining a receiver and field is riskier: "http request"
		// alone should not turn http.StatusBadRequest into a subject.
		if strings.Contains(name, ".") {
			if !terms.IdentifierChain(name) {
				return
			}
			for _, word := range terms.CodeWords(name) {
				if m.match(word) == 0 {
					return
				}
			}
		}
		previous = max(previous, last[name])
		last[name] = current
	}
	for path := range strings.FieldsFuncSeq(text, func(r rune) bool { return r != '_' && r != '.' && !unicode.IsLetter(r) && !unicode.IsNumber(r) }) {
		// Separate checks on the same field (e.g. request.mode) can cover
		// different cases. Retain the component names as well so a shared
		// local like retryDelay still matches settings.retryDelay.
		path = strings.Trim(path, ".")
		remember(path)
		if strings.Contains(path, ".") {
			for name := range strings.SplitSeq(path, ".") {
				remember(name)
			}
		}
	}
	return previous
}
