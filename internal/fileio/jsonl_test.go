package fileio

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestJSONLinesBoundary(t *testing.T) {
	text := strings.Repeat("x", maxJSONLineBytes-3)
	var buf bytes.Buffer
	if err := WriteJSONLine(&buf, text); err != nil {
		t.Fatal(err)
	}
	if buf.Len() != maxJSONLineBytes {
		t.Fatalf("size %d", buf.Len())
	}
	sc := JSONLines(&buf)
	if !sc.Scan() || len(sc.Bytes()) != maxJSONLineBytes-1 || sc.Scan() || sc.Err() != nil {
		t.Fatalf("line at the limit: %v", sc.Err())
	}
	for _, bad := range []any{text + "x", strings.Repeat("<", maxJSONLineBytes/4), func() {}} {
		buf.Reset()
		if err := WriteJSONLine(&buf, bad); err == nil || buf.Len() != 0 {
			t.Errorf("wrote %d bytes, err=%v", buf.Len(), err)
		}
	}
}

type shortLineWriter struct{}

func (shortLineWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestWriteJSONLineReportsShortWrite(t *testing.T) {
	if err := WriteJSONLine(shortLineWriter{}, "abc"); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("err=%v", err)
	}
}
