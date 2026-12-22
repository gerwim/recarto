package graph

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSearchContentMatchesLinesWithoutTerminators(t *testing.T) {
	e, wt := newTestEngine(t), t.TempDir()
	writeFile(t, wt, "lines.txt", "foo\nfoo\r\n\nfoo")
	for _, tc := range []struct {
		regex string
		want  int
	}{
		{`^foo$`, 3}, {`^$`, 1}, {`\Afoo\z`, 3}, {`foo\n`, 0},
	} {
		got, meta, err := e.SearchContentWithMeta(t.Context(), wt, tc.regex, ContentSearchOpts{Regex: true})
		if err != nil || len(got) != tc.want || meta.Total != tc.want {
			t.Errorf("%q matched %+v, %+v, %v, want %d", tc.regex, got, meta, err, tc.want)
		}
	}
}

func TestSearchContentKeepsLateMatchesAndRuneBoundaries(t *testing.T) {
	e, wt := newTestEngine(t), t.TempDir()
	const term = "費用🙋"
	long := strings.Repeat("ø🐞", 135)
	writeFile(t, wt, "lines.txt", "   "+long+term+"\n"+"  "+long+term+long+"\n"+term+long+"\n")
	got, err := e.SearchContent(t.Context(), wt, term, ContentSearchOpts{})
	if err != nil || len(got) != 3 {
		t.Fatalf("got %d lines, %v", len(got), err)
	}
	for i, m := range got {
		if m.Line != i+1 || !utf8.ValidString(m.Text) || !strings.Contains(m.Text, term) || len(m.Text) > maxLineLen {
			t.Errorf("excerpt %d: %d bytes, valid=%v, has match=%v", m.Line, len(m.Text), utf8.ValidString(m.Text), strings.Contains(m.Text, term))
		}
	}
}

func TestSearchContentOmitsStaleEnclosingSymbols(t *testing.T) {
	e, wt := newTestEngine(t), t.TempDir()
	const first = "package p\r\nfunc First() { /* needle */ }\r\n"
	indexInto(t, e, wt, "a.go", first)
	indexInto(t, e, wt, "b.go", first)
	writeFile(t, wt, "a.go", strings.Replace(first, "First", "Other", 1))
	m, err := e.SearchContent(t.Context(), wt, "needle", ContentSearchOpts{})
	if err != nil || len(m) != 2 || m[0].Symbol != "" || m[0].Kind != "" || !strings.Contains(m[1].Symbol, "First") || m[1].Kind == "" {
		t.Fatalf("stale and fresh symbols: %+v, %v", m, err)
	}
}
