package agy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gerwim/recarto/internal/agents"
)

type transcriptLine struct {
	StepIndex *int   `json:"step_index"`
	Content   string `json:"content"`
}

// loadTranscriptSteps reads the requested step_index contents from
// transcript_full.jsonl (falling back to transcriptPath when absent).
// Malformed lines are skipped; when a step appears multiple times, the last
// entry wins.
func loadTranscriptSteps(transcriptPath string, wanted map[int]bool) map[int]string {
	out := make(map[int]string, len(wanted))
	if transcriptPath == "" || len(wanted) == 0 {
		return out
	}

	f, err := openTranscript(transcriptPath)
	if err != nil {
		return out
	}
	defer func() { _ = f.Close() }()

	r := bufio.NewReaderSize(f, 64*1024)
	for {
		line, err := r.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			var entry transcriptLine
			if json.Unmarshal(trimmed, &entry) == nil && entry.StepIndex != nil && wanted[*entry.StepIndex] {
				out[*entry.StepIndex] = entry.Content
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return out
			}
			break
		}
	}
	return out
}

func openTranscript(transcriptPath string) (*os.File, error) {
	if filepath.Base(transcriptPath) == "transcript_full.jsonl" {
		return os.Open(transcriptPath)
	}
	fullPath := filepath.Join(filepath.Dir(transcriptPath), "transcript_full.jsonl")
	f, err := os.Open(fullPath)
	if errors.Is(err, fs.ErrNotExist) {
		return os.Open(transcriptPath)
	}
	return f, err
}

// extractReadOutput parses read_file's numbered transcript content into the
// numbered body, 1-based first/last line bounds, and optional total line count
// from the "Showing lines X-Y of Z" header. Non-text or unnumbered output
// returns ("", 0, 0, 0).
func extractReadOutput(content string) (body string, first, last, total int) {
	if content == "" {
		return "", 0, 0, 0
	}
	candidate := content
	if strings.HasPrefix(content, "Showing lines ") {
		candidate = content
	} else if idx := strings.Index(content, "\nShowing lines "); idx >= 0 {
		candidate = content[idx+1:]
	}

	if strings.HasPrefix(candidate, "Showing lines ") {
		firstLine, _, _ := strings.Cut(candidate, "\n")
		if _, afterOf, ok := strings.Cut(firstLine, " of "); ok {
			total = leadingPositiveInt(afterOf)
		}
	}

	first, last = agents.NumberedLines(candidate, ": ")
	if first < 1 || last < first {
		return "", 0, 0, 0
	}
	return candidate, first, last, total
}

func leadingPositiveInt(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0
	}
	n, err := strconv.Atoi(s[:i])
	if err != nil || n <= 0 {
		return 0
	}
	return n
}
