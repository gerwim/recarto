package ids

import (
	"sort"
	"testing"

	"github.com/google/uuid"
)

func TestNewFormatAndUniqueness(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 1000; i++ {
		id := New()
		if len(id) != 36 {
			t.Fatalf("id %q length = %d, want 36", id, len(id))
		}
		if seen[id] {
			t.Fatalf("duplicate id generated: %q", id)
		}
		seen[id] = true
	}
}

func TestNewIsTimeOrdered(t *testing.T) {
	const n = 200
	got := make([]string, n)
	for i := range got {
		got[i] = New()
	}
	sorted := make([]string, n)
	copy(sorted, got)
	sort.Strings(sorted)
	for i := range got {
		if got[i] != sorted[i] {
			t.Fatalf("UUIDv7 not lexicographically time-ordered at %d", i)
		}
	}
}

func TestNewNodePreservesUUIDAndSortOrder(t *testing.T) {
	var previous string
	for range 4096 {
		id := NewNode()
		if len(id) != 22 || id <= previous {
			t.Fatalf("unexpected node ID %q following %q", id, previous)
		}
		raw, err := ordered64.DecodeString(id)
		if err != nil {
			t.Fatal(err)
		}
		u, err := uuid.FromBytes(raw)
		if err != nil || u.Version() != 7 || u.Variant() != uuid.RFC4122 {
			t.Fatalf("node ID %q decoded to %v, %v", id, u, err)
		}
		previous = id
	}
}

func TestShort(t *testing.T) {
	cases := []struct {
		in, want string
	}{
		{"", ""},
		{"m1", "m1"},
		{"M1-AB", "m1ab"},
		{"019f2cd8-ebcd-7abf-90ea-b1fede977d31", "de977d31"},
		{"019F2CD8-EBCD-7ABF-90EA-B1FEDE977D31", "de977d31"},
	}
	for _, tc := range cases {
		if got := Short(tc.in); got != tc.want {
			t.Errorf("Short(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestUnwrapAndParseShort(t *testing.T) {
	if got := Unwrap("  [A1B2C3D4]  "); got != "A1B2C3D4" {
		t.Fatalf("Unwrap = %q, want A1B2C3D4", got)
	}
	if got := Unwrap("a1b2c3"); got != "a1b2c3" {
		t.Fatalf("Unwrap = %q, want a1b2c3", got)
	}

	valid := []struct {
		raw, wantHex, wantCanon string
	}{
		{"[A1B2C3D4]", "a1b2c3d4", "a1b2c3d4"},
		{"a1b2c3", "a1b2c3", "a1b2c3"},
		{"019f2cd8-ebcd", "019f2cd8ebcd", "019f2cd8-ebcd"},
		{"  [019f2cd8-ebcd-7abf-90ea-b1fede977d31] ", "019f2cd8ebcd7abf90eab1fede977d31", "019f2cd8-ebcd-7abf-90ea-b1fede977d31"},
	}
	for _, tc := range valid {
		hex, canon, ok := ParseShort(tc.raw)
		if !ok || hex != tc.wantHex || canon != tc.wantCanon {
			t.Errorf("ParseShort(%q) = (%q, %q, %v), want (%q, %q, true)", tc.raw, hex, canon, ok, tc.wantHex, tc.wantCanon)
		}
	}

	invalid := []string{
		"",
		"[]",
		"a1b2c",
		"[a1b2c]",
		"missing",
		"%abcde%",
		"_abcdef",
		"-abcdef",
		"abcdef-",
		"abc--def",
		"019f2cd8ebcd7abf90eab1fede977d310", // 33 hex chars
	}
	for _, raw := range invalid {
		if _, _, ok := ParseShort(raw); ok {
			t.Errorf("ParseShort(%q) = ok, want false", raw)
		}
	}
}
