package syncserver

import (
	"crypto/sha256"
	"crypto/subtle"
	"net/http"
	"strings"
)

const bearerPrefix = "Bearer "

// authEqual reports whether a and b are equal, in constant time regardless of
// length (hashing both to a fixed 32 bytes first, so a length mismatch alone
// leaks nothing beyond what comparing the hashes already does).
func authEqual(a, b string) bool {
	ah := sha256.Sum256([]byte(a))
	bh := sha256.Sum256([]byte(b))
	return subtle.ConstantTimeCompare(ah[:], bh[:]) == 1
}

// requireBearer wraps next with static-bearer-token auth against expected.
// A missing or mismatched token gets 401 before next ever runs.
func requireBearer(expected string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		h := r.Header.Get("Authorization")
		token, ok := strings.CutPrefix(h, bearerPrefix)
		if !ok || !authEqual(token, expected) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

// requireKey wraps next with static-bearer-token auth for ordinary sync and
// issue-reporting clients.
func (s *Server) requireKey(next http.HandlerFunc) http.HandlerFunc {
	return requireBearer(s.key, next)
}

// triageEnabled reports whether remote issue triage has a non-blank maintainer
// key distinct from the ordinary sync key.
func (s *Server) triageEnabled() bool {
	return strings.TrimSpace(s.triageKey) != "" && !authEqual(s.triageKey, s.key)
}

// requireTriageKey wraps next with maintainer bearer-token auth for /mcp.
func (s *Server) requireTriageKey(next http.HandlerFunc) http.HandlerFunc {
	return requireBearer(s.triageKey, next)
}
