package terms

import (
	"iter"
	"strings"
)

// CodeWords keeps numbered identifiers together in a search request.
// Count IPv6, S3 and x86 once each, without letting shared fragments
// such as "86" or "pv" stand in for the requested identifier.
func CodeWords(s string) iter.Seq2[int, string] {
	return parts(s, codeText)
}

// IndexWords also offers the unnumbered stem of a versioned name.
// A search for HTTP can match HTTP2, but the reverse needs the number.
// Yield the stem first so end offsets stay in order for passage selection.
func IndexWords(s string) iter.Seq2[int, string] {
	return func(yield func(int, string) bool) {
		for i, word := range CodeWords(s) {
			if n := stemLength(word); n >= 2 && n < len(word) && !yield(i, word[:n]) {
				return
			}
			if !yield(i, word) {
				return
			}
		}
	}
}

func stemLength(word string) int {
	for i := 0; i < len(word); i++ {
		if asciiDigit(word[i]) {
			return i
		}
	}
	return len(word)
}

// Join through a number without swallowing the next CamelCase word.
// Use the ordinary splitter for lookahead so a following word such as
// Client in S3Client always has the same boundaries.
func numberedBoundary(left, right string) bool {
	last := left[len(left)-1]
	if asciiDigit(right[0]) {
		// In render3DModel or enable2FA the number starts an acronym.
		if len(left) > 1 && 'a' <= last && last <= 'z' && startsNumberedAcronym(right) {
			return false
		}
		return true
	}
	afterNumber := asciiDigit(last)
	capital := len(left) == 1 && 'A' <= last && last <= 'Z'
	if !afterNumber && !capital {
		return false
	}
	next := firstComponent(right)
	numbered := len(next) < len(right) && asciiDigit(right[len(next)])
	if afterNumber {
		// A single suffix (i18n, K8s, P2P) or a short acronym
		// after a leading number (3D, 2FA).
		return !numbered && (len(next) == 1 || (asciiDigit(left[0]) && len(next) <= 3))
	}
	// Keep a single leading capital when the ordinary acronym rule
	// would split it off a numbered word (IPv4, OAuth2).
	return numbered
}

func startsNumberedAcronym(text string) bool {
	n := 1
	for n < len(text) && asciiDigit(text[n]) {
		n++
	}
	if n == len(text) || text[n] < 'A' || text[n] > 'Z' {
		return false
	}
	next := firstComponent(text[n:])
	return len(next) <= 3 && strings.ToUpper(next) == next
}

func firstComponent(text string) string {
	for _, w := range Words(text) {
		return w
	}
	return ""
}

func asciiDigit(b byte) bool { return '0' <= b && b <= '9' }
