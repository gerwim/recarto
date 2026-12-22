package graph

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func BenchmarkLargeContent(b *testing.B) {
	const size = 8 << 20
	for _, kind := range []string{"Binary", "Lines", "SingleLine"} {
		b.Run(kind, func(b *testing.B) {
			var body string
			switch kind {
			case "Binary":
				body = strings.Repeat("\x00", size)
			case "Lines":
				body = strings.Repeat(strings.Repeat("x", 79)+"\n", size/80) + "needle\n"
			case "SingleLine":
				body = strings.Repeat("x", size) + "needle\n"
			}
			dir := b.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "large"), []byte(body), 0o600); err != nil {
				b.Fatal(err)
			}
			root, err := openWorktree(dir)
			if err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				if err := root.Close(); err != nil {
					b.Error(err)
				}
			})
			re, err := compilePattern("needle", false, false)
			if err != nil {
				b.Fatal(err)
			}
			matcher := newLineMatcher(re)
			b.ReportAllocs()
			for b.Loop() {
				result := scanContent(b.Context(), root, []string{"large"}, matcher, ContentSearchOpts{MaxPerFile: 1, Limit: 1})[0]
				if result.unreadable || (result.total == 1) != (kind != "Binary") {
					b.Fatalf("scan: %+v", result)
				}
			}
		})
	}
}

func TestStreamMatchesLogicalLines(t *testing.T) {
	// Split CRLF, a Unicode word boundary and the needle across buffer
	// edges. Keep an unterminated full buffer at EOF as a real line.
	data := []byte(strings.Repeat("x", contentChunk-1) + "\r\n\n" +
		strings.Repeat("-", contentChunk-3) + "needle.needle\r\n" +
		strings.Repeat("x", contentChunk-1) + "éneedleλ needle\n" +
		strings.Repeat("y", 2*contentChunk) + "λ🍁\n" +
		strings.Repeat("z", contentChunk))
	for _, tc := range []struct {
		expr                 string
		literal, insensitive bool
	}{
		{"needle", true, false}, {"λ🍁", true, false},
		{"NEEDLE", true, true}, {"^x+$", false, false}, {"^$", false, false},
		{"^y+λ🍁$", false, false}, {"^z+$", false, false}, {"(?:y+|z+)", false, false},
		{"^.{12}.*$", false, false}, {"$", false, false}, {"^", false, false},
	} {
		t.Run(tc.expr, func(t *testing.T) {
			re, err := compilePattern(tc.expr, !tc.literal, tc.insensitive)
			if err != nil {
				t.Fatal(err)
			}
			m := newLineMatcher(re)
			checkContentStream(t, data, m)
		})
	}
	for _, hash := range []string{"", sha256hex(data), "old file hash"} {
		m := lineMatcher{required: []byte("needle"), word: true}
		if hash != "" {
			m.exclude = map[string]*excludedLines{"fixture": {hash: hash, lines: map[int]int{3: 1, 4: 1}}}
		}
		checkContentStream(t, data, m)
	}
}

func checkContentStream(t *testing.T, data []byte, m lineMatcher) {
	t.Helper()
	ctx := t.Context()
	for _, keep := range []int{0, 6} {
		want := scanLines(ctx, m, "fixture", data, keep, false)
		got, err := scanStream(ctx, bytes.NewReader(data), int64(len(data)), m, "fixture", keep, false)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("keep %d: stream %+v (%v), contiguous %+v", keep, got, err, want)
		}
	}
}

type chunkProbe struct {
	io.ReaderAt
	maxRead, reads int
	failAt         int
	cancel         context.CancelFunc
}

func (p *chunkProbe) ReadAt(buf []byte, off int64) (int, error) {
	p.maxRead = max(p.maxRead, len(buf))
	p.reads++
	if p.reads == p.failAt {
		return 0, io.ErrClosedPipe
	}
	if p.cancel != nil {
		p.cancel()
	}
	return p.ReaderAt.ReadAt(buf, off)
}

func TestStreamBinaryCancellationAndTruncation(t *testing.T) {
	data := bytes.Repeat([]byte{'x'}, streamThreshold+1)
	match := lineMatcher{literal: true, required: []byte("needle")}
	data[binaryProbe-1] = 0
	r := &chunkProbe{ReaderAt: bytes.NewReader(data)}
	got, err := scanStream(t.Context(), r, int64(len(data)), match, "data", 1, false)
	if err != nil || got.total != 0 || r.reads != 1 || r.maxRead > contentChunk {
		t.Errorf("binary probe read %d chunks of %d: %+v %v", r.reads, r.maxRead, got, err)
	}
	data[binaryProbe-1] = 'x'
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r = &chunkProbe{ReaderAt: bytes.NewReader(data), cancel: cancel}
	if _, err := scanStream(ctx, r, int64(len(data)), match, "data", 1, false); !errors.Is(err, context.Canceled) || r.reads != 1 {
		t.Errorf("cancellation after %d chunks: %v", r.reads, err)
	}
	if _, err := scanStream(t.Context(), bytes.NewReader(data), int64(len(data)+1), match, "data", 1, false); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("truncated read: %v", err)
	}
}

func TestLongLineErrorsAreNotMatches(t *testing.T) {
	// Reads 1 and 2 establish the length. A failure during either a
	// second pass for the anchored regex or the excerpt is not EOF.
	data := bytes.Repeat([]byte{'x'}, contentChunk+1)
	re, err := compilePattern("^x+$", true, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, fail := range []int{3, 4, 5} {
		f := &chunkProbe{ReaderAt: bytes.NewReader(data), failAt: fail}
		got, err := scanStream(t.Context(), f, int64(len(data)), newLineMatcher(re), "data", 1, true)
		if !errors.Is(err, io.ErrClosedPipe) || got.total != 0 || len(got.hits) > 0 {
			t.Errorf("failure at read %d: %+v, %v", fail, got, err)
		}
	}
}

func TestStreamWorktreeAndPortableReaders(t *testing.T) {
	dir := t.TempDir()
	body := strings.Repeat("x", streamThreshold+1) + " needle\r\n"
	writeFile(t, dir, "nested/file", body)
	for _, open := range []func(string) (worktreeFiles, error){openWorktree, openPortableWorktree} {
		root, err := open(dir)
		if err != nil {
			t.Fatal(err)
		}
		m := lineMatcher{required: []byte("needle"), word: true}
		scan, err := scanFile(t.Context(), root, m, "nested/file", 1, false, &bytes.Buffer{})
		if err := root.Close(); err != nil {
			t.Error(err)
		}
		if err != nil || len(scan.hits) != 1 || scan.hits[0].offset != streamThreshold+2 || scan.hits[0].hash != sha256hex([]byte(body)) {
			t.Errorf("got %+v, %v", scan, err)
		}
	}
}

func TestStreamKeepsVisibleTextNearWhitespace(t *testing.T) {
	space := strings.Repeat("\u3000", contentChunk)
	data := []byte(space + "needle\nneedle" + space + "\r\n" + space + "needle" + space +
		"\nneedle" + space + "needle\n" + space)
	for _, expr := range []string{"^", "$", "needle"} {
		re, err := compilePattern(expr, true, false)
		if err != nil {
			t.Fatal(err)
		}
		checkContentStream(t, data, newLineMatcher(re))
	}
}

func TestSearchDetectsChangedFileLengths(t *testing.T) {
	m := lineMatcher{required: []byte("needle"), literal: true}
	for _, size := range []int{32, streamThreshold + 1, 2 << 20} {
		data := []byte("needle" + strings.Repeat(".", size))
		for _, change := range []int{-1, 1} {
			want := io.ErrUnexpectedEOF
			if change > 0 {
				want = errFileGrew
			}
			n := int64(len(data) - change)
			probe := &chunkProbe{ReaderAt: bytes.NewReader(data)}
			if _, err := readSourceBytes(probe, n, &bytes.Buffer{}); !errors.Is(err, want) {
				t.Errorf("size %d changed by %d, buffered read returned %v", n, change, err)
			}
			if _, err := scanStream(t.Context(), bytes.NewReader(data), n, m, "file", 1, false); !errors.Is(err, want) {
				t.Errorf("size %d changed by %d, streamed read returned %v", n, change, err)
			}
		}
	}
	// The stat raced an append. Bound each worker by the expected size.
	probe := &chunkProbe{ReaderAt: bytes.NewReader(make([]byte, 2<<20))}
	_, err := readSourceBytes(probe, 20, &bytes.Buffer{})
	if !errors.Is(err, errFileGrew) || probe.maxRead != 21 || probe.reads != 1 {
		t.Errorf("read %d blocks of %d after append: %v", probe.reads, probe.maxRead, err)
	}
}

func FuzzStreamLikeBuffer(f *testing.F) {
	var matchers []lineMatcher
	for _, expr := range []string{"^", "$", "^.*needle.*$", "λ|🍁", "�", "(?i)needle"} {
		re, err := compilePattern(expr, true, false)
		if err != nil {
			f.Fatal(err)
		}
		matchers = append(matchers, newLineMatcher(re))
	}
	const needle = "needle"
	matchers = append(matchers, lineMatcher{required: []byte(needle), literal: true}, lineMatcher{required: []byte(needle), word: true})
	for i := range matchers {
		f.Add([]byte("λ🍁\r\n\nneedle.needle"), byte(i), byte(7))
		f.Add([]byte("\r\n\u3000\xef\xbf\xbd\x80"), byte(i), byte(1))
	}
	f.Fuzz(func(t *testing.T, middle []byte, kind, gap byte) {
		if len(middle) > 1024 {
			t.Skip()
		}
		// Move delimiters, invalid bytes and partial runes across the read
		// boundary. The first chunk always contains the binary probe.
		pad := contentChunk - int(gap)
		left := []byte{' '}
		if gap%2 == 0 {
			left[0] = 'x'
		}
		data := bytes.Repeat(left, pad)
		data = append(data, middle...)
		data = append(data, "needle\n"...)
		data = append(data, bytes.Repeat([]byte{'\t'}, contentChunk)...)
		data = append(data, middle...)
		checkContentStream(t, data, matchers[int(kind)%len(matchers)])
	})
}
