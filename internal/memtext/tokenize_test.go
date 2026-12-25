package memtext

import (
	"strings"
	"testing"
)

func hasAll(got []string, want ...string) bool {
	set := map[string]bool{}
	for _, g := range got {
		set[g] = true
	}
	for _, w := range want {
		if !set[w] {
			return false
		}
	}
	return true
}

func TestTokenizeSplitsIdentifiers(t *testing.T) {
	got := Tokenize("getUserConfig")
	if !hasAll(got, "getuserconfig", "get", "user", "config") {
		t.Errorf("camelCase split missing parts: %v", got)
	}

	got = Tokenize("auth_token-refresh.go")
	if !hasAll(got, "auth", "token", "refresh", "go") {
		t.Errorf("separator split missing parts: %v", got)
	}

	got = Tokenize("HTTPServer")
	if !hasAll(got, "http", "server") {
		t.Errorf("acronym split missing parts: %v", got)
	}

	// Deduped + lowercased.
	got = Tokenize("Foo foo FOO")
	if strings.Count(strings.Join(got, " "), "foo") != 1 {
		t.Errorf("expected deduped lowercase tokens, got %v", got)
	}
}

func BenchmarkMemoryTerms(b *testing.B) {
	const text = "Restore the client after HTTPServer failure. Run RetryWithDelay in src/billing/order_status.cs or set retryLimitMs=30."
	b.ReportAllocs()
	for b.Loop() {
		Tokenize(text)
	}
}
