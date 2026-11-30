package agy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeJSONL(t *testing.T, path string, lines []string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func jsonlEntry(t *testing.T, step int, content string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"step_index": step, "content": content})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestLoadTranscriptStepsPreferenceFallbackAndLongLines(t *testing.T) {
	dir := t.TempDir()
	shortPath := filepath.Join(dir, "transcript.jsonl")
	fullPath := filepath.Join(dir, "transcript_full.jsonl")

	longPayload := "Showing lines 1-2 of 2\n1: " + strings.Repeat("x", 128*1024) + "\n2: end\n"
	writeJSONL(t, shortPath, []string{
		jsonlEntry(t, 4, "Showing lines 1-1 of 1\n1: truncated\n"),
	})
	writeJSONL(t, fullPath, []string{
		`{corrupt json line`,
		jsonlEntry(t, 4, "Showing lines 1-1 of 1\n1: older\n"),
		jsonlEntry(t, 4, longPayload),
	})

	steps := loadTranscriptSteps(shortPath, map[int]bool{4: true, 9: true})
	if steps[4] != longPayload {
		t.Fatalf("expected transcript_full.jsonl last-entry-wins long payload, got len=%d", len(steps[4]))
	}
	if _, ok := steps[9]; ok {
		t.Fatalf("unexpected step 9")
	}

	// Fallback to transcriptPath when transcript_full.jsonl is absent.
	dir2 := t.TempDir()
	onlyShort := filepath.Join(dir2, "transcript.jsonl")
	writeJSONL(t, onlyShort, []string{jsonlEntry(t, 2, "Showing lines 1-1 of 1\n1: fallback\n")})
	steps2 := loadTranscriptSteps(onlyShort, map[int]bool{2: true})
	if !strings.Contains(steps2[2], "1: fallback") {
		t.Fatalf("expected fallback to transcript.jsonl, got %q", steps2[2])
	}

	// Missing file returns empty map cleanly.
	steps3 := loadTranscriptSteps(filepath.Join(dir2, "missing.jsonl"), map[int]bool{1: true})
	if len(steps3) != 0 {
		t.Fatalf("expected empty map for missing file, got %v", steps3)
	}
}

func TestExtractReadOutput(t *testing.T) {
	cases := []struct {
		name      string
		content   string
		wantFirst int
		wantLast  int
		wantTotal int
		wantEmpty bool
	}{
		{
			name:      "whole file",
			content:   "Showing lines 1-3 of 3\n1: a\n2: b\n3: c\n",
			wantFirst: 1, wantLast: 3, wantTotal: 3,
		},
		{
			name:      "ranged with prefix and byte-truncation suffix",
			content:   "preamble\nShowing lines 801-803 of 2000 (truncated at 45KB)\n801: x\n802: y\n803: z\n",
			wantFirst: 801, wantLast: 803, wantTotal: 2000,
		},
		{
			name:      "single line",
			content:   "Showing lines 1-1 of 10\n1: only\n",
			wantFirst: 1, wantLast: 1, wantTotal: 10,
		},
		{
			name:      "non-text or image output",
			content:   "Binary/image content (1024 bytes)",
			wantEmpty: true,
		},
		{
			name:      "empty output",
			content:   "",
			wantEmpty: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, first, last, total := extractReadOutput(tc.content)
			if tc.wantEmpty {
				if body != "" || first != 0 || last != 0 || total != 0 {
					t.Fatalf("got (%q, %d, %d, %d), want empty", body, first, last, total)
				}
				return
			}
			if first != tc.wantFirst || last != tc.wantLast || total != tc.wantTotal {
				t.Fatalf("got (%d, %d, %d), want (%d, %d, %d)", first, last, total, tc.wantFirst, tc.wantLast, tc.wantTotal)
			}
			if body == "" {
				t.Fatalf("expected non-empty body")
			}
		})
	}
}
