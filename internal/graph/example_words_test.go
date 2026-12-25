package graph

import (
	"slices"
	"testing"
)

func TestSampleInputQuestion(t *testing.T) {
	for _, tc := range []struct {
		text, description string
	}{
		{`How do I remove the leading prefix "key:" from "key:key:42"?`, "How do I remove the leading prefix from?"},
		{"Can the IPv4 parser read 127.0.0.255 with leading zeros?", "Can the IPv4 parser read with leading zeros?"},
		{"What reads a hexadecimal integer from a buffer containing 0aF0?", "What reads a hexadecimal integer from a buffer containing?"},
		{"What reads a hexadecimal integer from a buffer containing 0xDEAD?", "What reads a hexadecimal integer from a buffer containing?"},
		{"Which prerelease sorts first, 3.4.0-beta.21 or 3.4.0-beta.22?", "Which prerelease sorts first, or?"},
		{"Can I turn an ISO timestamp like 2021-12-03T10:22:05+02:00 into seconds?", "Can I turn an ISO timestamp like into seconds?"},
	} {
		q := parseConcept(tc.text)
		want := parseConcept(tc.description)
		got, ok := q.withoutSamples()
		if !ok || got.text != q.text || !slices.Equal(got.words, want.words) {
			t.Errorf("%q => %q (%t), want %q; initial %q", q.text, got.words, ok, want.words, q.words)
		}
	}
}

func TestSampleInputKeepsConstraints(t *testing.T) {
	for _, text := range []string{
		"How do I use 2FA with S3 and IPv4?",
		"Can this unit rotate 3D images?",
		"What changes if the request returns HTTP 301?",
		"What if the date contains a year before 0100?",
		"Can it parse 1.2.3?",
		`How do I remove the prefix "key:" from "key:key:42"?`,
		"What checks the header for a version like `1.2.3`?",
		"What checks the header in src/version.go for version 1.2.3?",
		"Can CheckHeaderVersion handle a value like 1.2.3?",
		"Which tests cover version 1.2.3 in the request header?",
		"Which function sets the default header version 2.4.0",
	} {
		if got, ok := parseConcept(text).withoutSamples(); ok {
			t.Errorf("unexpected retry for %q with %q", text, got.words)
		}
	}
}

func TestSampleInputRecovery(t *testing.T) {
	for _, mode := range []string{"0", "fast", ""} {
		t.Run("semantic="+mode, func(t *testing.T) {
			t.Setenv("RECARTO_SEMANTIC", mode)
			e, wt := indexedWorktree(t, map[string][]byte{
				"stream.rs": []byte("pub fn read_hexadecimal_integer() {}\n"),
			})
			question := "What reads a hexadecimal integer from a buffer containing 0aF0?"
			got, err := e.Search(t.Context(), wt, question, "", "", 5)
			if err != nil || len(got) != 1 || got[0].Name != "read_hexadecimal_integer" {
				t.Fatalf("search = %+v, %v", got, err)
			}
			other := "What reads a hexadecimal integer from MissingTransport containing 0aF0?"
			if got, err := e.Search(t.Context(), wt, other, "", "", 5); err != nil || len(got) > 0 {
				t.Fatalf("unsupported backend: %+v, %v", got, err)
			}
		})
	}
}
