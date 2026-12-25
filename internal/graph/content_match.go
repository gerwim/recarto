package graph

import (
	"bytes"
	"regexp"
	"regexp/syntax"
	"strings"
	"unicode"
	"unicode/utf8"
)

// requiredLiteral returns a literal substring that EVERY match of the pattern
// must contain, or "" when none can be proven. It is deliberately conservative:
// alternations and case-folded literals yield "" (scan everything) rather than
// risk skipping a matching file. Zero-width assertions (\b, ^, $) are skipped
// without invalidating their siblings, so the common `\bIdentifier\b` reference
// search gets its identifier as the filter.
func requiredLiteral(re *syntax.Regexp) string {
	switch re.Op {
	case syntax.OpLiteral:
		if re.Flags&syntax.FoldCase != 0 || strings.ContainsRune(string(re.Rune), utf8.RuneError) {
			return "" // Folded letters and invalid UTF-8 can match other byte sequences.
		}
		return string(re.Rune)
	case syntax.OpConcat:
		best := ""
		for _, s := range re.Sub {
			if l := requiredLiteral(s); len(l) > len(best) {
				best = l
			}
		}
		return best
	case syntax.OpCapture:
		return requiredLiteral(re.Sub[0])
	case syntax.OpPlus:
		return requiredLiteral(re.Sub[0]) // one occurrence is guaranteed
	case syntax.OpRepeat:
		if re.Min >= 1 {
			return requiredLiteral(re.Sub[0])
		}
	}
	return "" // alternation, star, quest, classes, …: nothing provably required
}

// hasLineAnchors reports whether the pattern uses ^/$ (or \A/\z) assertions,
// which match differently against a whole file than against a single line.
func hasLineAnchors(re *syntax.Regexp) bool {
	switch re.Op {
	case syntax.OpBeginText, syntax.OpEndText, syntax.OpBeginLine, syntax.OpEndLine:
		return true
	}
	for _, sub := range re.Sub {
		if hasLineAnchors(sub) {
			return true
		}
	}
	return false
}

// compilePattern builds the line matcher. A literal pattern is quoted so regex
// metacharacters are matched verbatim; case-insensitivity is a regex flag either way.
func compilePattern(pattern string, asRegex, ignoreCase bool) (*regexp.Regexp, error) {
	expr := pattern
	if !asRegex {
		expr = regexp.QuoteMeta(pattern)
	}
	if ignoreCase {
		expr = "(?i)" + expr
	}
	return regexp.Compile(expr)
}

// CheckPattern validates a content-search pattern without reading any files.
func CheckPattern(pattern string, regex, ignoreCase bool) error {
	_, err := compilePattern(pattern, regex, ignoreCase)
	return err
}

// Prepare whole-file rejection and line matching once per query. A
// required literal rules out most files without interpreting the regexp.
// Whole-file matching is unsafe for assertions that refer to line ends.
type lineMatcher struct {
	re                 *regexp.Regexp
	short              *shortPattern
	required           []byte
	literal, wholeFile bool
	word               bool
	exclude            map[string]*excludedLines
}

func newLineMatcher(re *regexp.Regexp) lineMatcher {
	tree, err := syntax.Parse(re.String(), syntax.Perl)
	if err != nil {
		return lineMatcher{re: re}
	}
	required := []byte(requiredLiteral(tree))
	return lineMatcher{
		re: re, short: compileShort(tree), required: required,
		literal:   tree.Op == syntax.OpLiteral && len(required) > 0,
		wholeFile: len(required) == 0 && !hasLineAnchors(tree),
	}
}

func (m lineMatcher) possible(content []byte) bool {
	if len(m.required) > 0 {
		return bytes.Contains(content, m.required)
	}
	if m.short != nil {
		i, certain := m.short.index(content)
		return !certain || i >= 0
	}
	return !m.wholeFile || m.re.Match(content)
}

// Once a file has enough matches for this page, only the count matters.
func (m lineMatcher) find(line []byte, needPosition bool, skip int) (int, int, bool) {
	if m.word {
		return wordIndex(line, m.required, skip)
	}
	if m.literal {
		i := bytes.Index(line, m.required)
		return i, i + len(m.required), i >= 0
	}
	if m.short != nil {
		if i, certain := m.short.index(line); certain {
			return i, i + m.short.width, i >= 0
		}
	}
	if !needPosition {
		return 0, 0, m.re.Match(line)
	}
	if loc := m.re.FindIndex(line); loc != nil {
		return loc[0], loc[1], true
	}
	return 0, 0, false
}

const maxLineLen = 240

// Preserve the match and as much surrounding text as fits. Keep the
// beginning when the match itself is longer than the entire budget.
func lineExcerpt(line []byte, start, end int) string {
	left := bytes.TrimLeftFunc(line, unicode.IsSpace)
	skip := len(line) - len(left)
	line = bytes.TrimRightFunc(left, unicode.IsSpace)
	return renderLine(line, start-skip, end-skip)
}

// renderLine takes an already trimmed line and match offsets relative to it.
func renderLine(line []byte, start, end int) string {
	if len(line) <= maxLineLen {
		return strings.ToValidUTF8(string(line), "?")
	}
	start = min(len(line), max(0, start))
	end = min(len(line), max(0, end))
	const mark = "…"
	room := maxLineLen - 2*len(mark)
	// Don't drop part of an otherwise complete match to add ellipses.
	if width := end - start; width > room && width <= maxLineLen {
		return strings.ToValidUTF8(string(line[start:end]), "?")
	}
	lo := min(start-max(0, room-(end-start))/2, len(line)-room)
	lo = max(0, lo)
	hi := lo + room
	for lo < hi && !utf8.RuneStart(line[lo]) {
		lo++
	}
	for hi > lo && hi < len(line) && !utf8.RuneStart(line[hi]) {
		hi--
	}
	var b strings.Builder
	b.Grow(maxLineLen)
	if lo > 0 {
		b.WriteString(mark)
	}
	b.Write(line[lo:hi])
	if hi < len(line) {
		b.WriteString(mark)
	}
	return strings.ToValidUTF8(b.String(), "?")
}
