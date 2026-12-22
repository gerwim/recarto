package graph

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"math"
	"unicode"
	"unicode/utf8"
)

const contentChunk = 64 << 10

// Large-file scans use bounded buffers. A second read of a long line or a
// short excerpt stays on the same descriptor, even if the path is replaced.
type contentStream struct {
	ctx      context.Context
	file     io.ReaderAt
	size     int
	path     string
	matcher  lineMatcher
	keep     int
	annotate bool
	err      error
	scratch  []byte
}

// ReaderAt also records read errors for regexp.FindReaderIndex, which treats
// every error from its RuneReader as end-of-input.
func (s *contentStream) ReadAt(buf []byte, off int64) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if err := s.ctx.Err(); err != nil {
		s.err = err
		return 0, err
	}
	n, err := s.file.ReadAt(buf, off)
	if n == len(buf) && err == io.EOF {
		err = nil
	}
	if n < len(buf) && (err == nil || err == io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	if err != nil {
		s.err = err
	}
	return n, err
}

func scanStream(ctx context.Context, file io.ReaderAt, size int64, matcher lineMatcher, path string, keep int, noSymbols bool) (fileScan, error) {
	if size < 0 || size > math.MaxInt {
		return fileScan{}, io.ErrShortBuffer
	}
	s := contentStream{
		ctx: ctx, file: file, size: int(size), path: path,
		matcher: matcher, keep: keep, annotate: keep > 0 && !noSymbols,
	}
	var ignore map[int]int
	excluded := matcher.exclude[path]
	if excluded != nil {
		ignore = excluded.lines
	}
	scan, hash, err := s.lines(ignore)
	if err == nil && excluded != nil && hash != "" && hash != excluded.hash {
		// Declarations and disambiguated calls came from another file
		// version. Search again without suppressing their line numbers.
		scan, _, err = s.lines(nil)
	}
	return scan, err
}

func (s *contentStream) lines(ignore map[int]int) (fileScan, string, error) {
	var src io.Reader = io.NewSectionReader(s, 0, int64(s.size))
	digest := sha256.New()
	if s.annotate || len(ignore) > 0 {
		src = io.TeeReader(src, digest)
	}
	reader := bufio.NewReaderSize(src, contentChunk)
	head, err := reader.Peek(min(binaryProbe, s.size))
	if err != nil || looksBinary(head) {
		return fileScan{}, "", err
	}

	var scan fileScan
	for off, num := 0, 1; off < s.size; num++ {
		if err := s.ctx.Err(); err != nil {
			return fileScan{}, "", err
		}
		data, width, consumed, err := readLogicalLine(reader)
		if err != nil {
			return fileScan{}, "", err
		}
		s.matchLine(&scan, data, num, off, width, ignore[num])
		if s.err != nil {
			return fileScan{}, "", s.err
		}
		off += consumed
	}
	var extra [1]byte
	if n, err := s.file.ReadAt(extra[:], int64(s.size)); n > 0 {
		return fileScan{}, "", errFileGrew
	} else if err != nil && err != io.EOF {
		return fileScan{}, "", err
	}
	if len(ignore) == 0 && (!s.annotate || len(scan.hits) == 0) {
		return scan, "", nil
	}
	hash := hex.EncodeToString(digest.Sum(nil))
	for i := range scan.hits {
		scan.hits[i].hash = hash
	}
	return scan, hash, nil
}

func (s *contentStream) matchLine(scan *fileScan, data []byte, num, off, width, skip int) {
	show := scan.total < s.keep
	var start, end int
	var found bool
	if data != nil {
		start, end, found = s.matcher.find(data, show, skip)
	} else {
		start, end, found = s.findLong(off, width, skip)
	}
	if !found || s.err != nil {
		return
	}
	scan.total++
	if !show {
		return
	}
	hit := contentHit{offset: off + start}
	hit.Path, hit.Line = s.path, num
	if data == nil {
		hit.Text = s.longExcerpt(off, width, start, end)
	} else {
		hit.Text = lineExcerpt(data, start, end)
	}
	scan.hits = append(scan.hits, hit)
}

// readLogicalLine returns the line without LF or CRLF and its full byte
// extent. Lines larger than the reader buffer are represented by length
// alone. Empty lines have a non-nil, zero-length slice.
func readLogicalLine(r *bufio.Reader) (data []byte, width, consumed int, err error) {
	var cr bool
	for {
		part, readErr := r.ReadSlice('\n')
		consumed += len(part)
		if readErr == bufio.ErrBufferFull {
			cr = part[len(part)-1] == '\r'
			continue
		}
		if readErr != nil && readErr != io.EOF {
			return nil, 0, 0, readErr
		}
		if consumed == 0 {
			return nil, 0, 0, io.ErrUnexpectedEOF
		}
		width = consumed
		if readErr == nil {
			width--
			if len(part) > 1 {
				cr = part[len(part)-2] == '\r'
			}
			if cr {
				width--
			}
		}
		if consumed == len(part) {
			data = part[:width]
		}
		return data, width, consumed, nil
	}
}

// A zero-width match can point into an arbitrarily large indentation.
// Trim from the actual line boundaries, revisiting any partial rune at
// the end of a block, then render a small window around the match.
func (s *contentStream) longExcerpt(off, width, start, end int) string {
	lo, hi := 0, width
	for lo < hi && s.err == nil {
		n := min(hi-lo, contentChunk)
		left := bytes.TrimLeftFunc(s.window(off+lo, n), unicode.IsSpace)
		lo += n - len(left)
		if len(left) >= utf8.UTFMax || hi-lo == len(left) {
			break
		}
	}
	for lo < hi && s.err == nil {
		n := min(hi-lo, contentChunk)
		right := bytes.TrimRightFunc(s.window(off+hi-n, n), unicode.IsSpace)
		hi -= n - len(right)
		if len(right) >= utf8.UTFMax || hi-lo == len(right) {
			break
		}
	}
	if s.err != nil || lo == hi {
		return ""
	}
	start = min(hi, max(lo, start))
	lo = max(lo, start-2*maxLineLen)
	hi = start + min(hi-start, 2*maxLineLen)
	return renderLine(s.window(off+lo, hi-lo), start-lo, end-lo)
}

func (s *contentStream) window(off, n int) []byte {
	if cap(s.scratch) < n {
		s.scratch = make([]byte, n, min(math.MaxInt-utf8.UTFMax, n)+utf8.UTFMax)
	}
	b := s.scratch[:n]
	_, s.err = s.ReadAt(b, int64(off))
	return b
}

// Match one logical line without allocating the line. Regex anchors see
// exactly its bounds. Literal windows overlap enough for both the needle
// and the rune immediately on either side of an identifier.
func (s *contentStream) findLong(off, width, skip int) (int, int, bool) {
	m := s.matcher
	if !m.literal && !m.word {
		r := bufio.NewReaderSize(io.NewSectionReader(s, int64(off), int64(width)), contentChunk)
		if pos := m.re.FindReaderIndex(r); pos != nil {
			return pos[0], pos[1], true
		}
		return 0, 0, false
	}
	if len(m.required) > width {
		return 0, 0, false
	}
	for pos := 0; pos < width; {
		left := max(0, pos-utf8.UTFMax)
		next := pos + min(contentChunk, width-pos)
		right := next + min(width-next, len(m.required))
		right += min(width-right, utf8.UTFMax)
		data := s.window(off+left, right-left)
		if s.err != nil {
			break
		}
		if m.word {
			start, end, ok := wordRange(data, m.required, pos-left, next-left, &skip)
			if ok {
				return left + start, left + end, true
			}
		} else if i := bytes.Index(data[pos-left:], m.required); i >= 0 {
			return pos + i, pos + i + len(m.required), true
		}
		pos = next
	}
	return 0, 0, false
}
