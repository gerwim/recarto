// Package ids generates time-ordered unique identifiers.
package ids

import (
	"encoding/base64"
	"strings"

	"github.com/google/uuid"
)

const (
	// ShortLen is the length of the displayed random suffix of a UUIDv7 ID.
	ShortLen = 8
	// MinShortLen is the minimum number of hex characters accepted for short-ID resolution.
	MinShortLen = 6
)

// New returns a time-ordered UUIDv7 as a 36-char string.
// UUIDv7 values sort lexicographically by creation time, which gives the
// SQLite primary-key index good locality and lets us order records by id.
func New() string {
	return uuid.Must(uuid.NewV7()).String()
}

// The URL-safe alphabet in byte order preserves UUIDv7 ordering under
// SQLite's BINARY collation. Omit padding to keep all 128 bits in 22 bytes.
var ordered64 = base64.NewEncoding("-0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ_abcdefghijklmnopqrstuvwxyz").WithPadding(base64.NoPadding)

// NewNode returns a compact UUIDv7 for graph nodes. It is opaque to callers
// and can coexist with earlier 36-character IDs. Memory IDs use New.
func NewNode() string {
	id := uuid.Must(uuid.NewV7())
	return ordered64.EncodeToString(id[:])
}

// Short returns the compact display suffix of id: the last ShortLen lowercase
// hex characters (ignoring hyphens). For synthetic IDs of length <= ShortLen it
// returns the lowercased hyphen-stripped string; for "" it returns "".
func Short(id string) string {
	s := strings.ToLower(strings.ReplaceAll(id, "-", ""))
	if len(s) <= ShortLen {
		return s
	}
	return s[len(s)-ShortLen:]
}

// Unwrap trims whitespace and removes one pair of surrounding [...] brackets if present.
func Unwrap(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) >= 2 && s[0] == '[' && s[len(s)-1] == ']' {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	return s
}

// ParseShort validates raw as a short hex prefix/suffix candidate (>= MinShortLen
// and <= 32 hex chars, optional single hyphens between hex chars, optional [...] wrapper).
// Returns (hexOnly, canonicalWithHyphens, ok). Both returned strings are lowercase.
func ParseShort(raw string) (hex, canonical string, ok bool) {
	s := strings.ToLower(Unwrap(raw))
	if s == "" {
		return "", "", false
	}
	hexBuf := make([]byte, 0, len(s))
	prevHyphen := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f'):
			hexBuf = append(hexBuf, c)
			prevHyphen = false
		case c == '-':
			if len(hexBuf) == 0 || prevHyphen {
				return "", "", false
			}
			prevHyphen = true
		default:
			return "", "", false
		}
	}
	if prevHyphen || len(hexBuf) < MinShortLen || len(hexBuf) > 32 {
		return "", "", false
	}
	return string(hexBuf), s, true
}
