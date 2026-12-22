package graph

import (
	"regexp/syntax"
	"unicode"
	"unicode/utf8"
)

// shortPattern matches ASCII literals with case folding or surrounding
// \b assertions. Each bit in the Shift-And state represents a prefix
// ending at this byte. Even overlapping prefixes take one step per byte.
type shortPattern struct {
	positions [256]uint64
	complete  uint64
	width     int
	boundary  bool
}

func compileShort(re *syntax.Regexp) *shortPattern {
	boundary := re.Op == syntax.OpConcat && len(re.Sub) == 3 &&
		re.Sub[0].Op == syntax.OpWordBoundary && re.Sub[2].Op == syntax.OpWordBoundary
	if boundary {
		re = re.Sub[1]
	}
	if re.Op != syntax.OpLiteral || len(re.Rune) == 0 || len(re.Rune) > 64 {
		return nil
	}
	fold := re.Flags&syntax.FoldCase != 0
	if !boundary && !fold {
		return nil // Plain literals already use bytes.Index.
	}
	if boundary && (!syntax.IsWordChar(re.Rune[0]) || !syntax.IsWordChar(re.Rune[len(re.Rune)-1])) {
		return nil
	}
	p := &shortPattern{width: len(re.Rune), boundary: boundary}
	p.complete = 1 << (p.width - 1)
	for i, r := range re.Rune {
		if r >= utf8.RuneSelf {
			return nil
		}
		p.positions[r] |= 1 << i
		if fold {
			for other := unicode.SimpleFold(r); other != r; other = unicode.SimpleFold(other) {
				if other < utf8.RuneSelf {
					p.positions[other] |= 1 << i
				} else {
					// K and S have non-ASCII variants. Mark their leading
					// UTF-8 bytes for a full regexp check on that line.
					p.positions[string(other)[0]] = 1
				}
			}
		}
	}
	return p
}

// index returns -1 for no match. A false second result asks the caller
// to use regexp because a Unicode fold could change the first match.
func (p *shortPattern) index(text []byte) (int, bool) {
	var state uint64
	for i, b := range text {
		mask := p.positions[b]
		if b >= utf8.RuneSelf && mask != 0 {
			return 0, false
		}
		state = (state<<1 | 1) & mask
		if state&p.complete == 0 {
			continue
		}
		start := i + 1 - p.width
		// Go regexp word boundaries only consider ASCII word characters.
		if p.boundary && ((start > 0 && syntax.IsWordChar(rune(text[start-1]))) ||
			(i+1 < len(text) && syntax.IsWordChar(rune(text[i+1])))) {
			continue
		}
		return start, true
	}
	return -1, true
}
