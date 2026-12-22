package graph

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// TestRequiredLiteral exercises the conservative required-literal extractor that
// powers the grep pre-filter. A non-empty result must be a substring of EVERY
// possible match of the pattern; "" means "cannot prove one, scan everything".
func TestRequiredLiteral(t *testing.T) {
	cases := []struct {
		expr, want string
	}{
		{`IRequestExecutor`, "IRequestExecutor"},     // plain literal
		{`\bIRequestExecutor\b`, "IRequestExecutor"}, // zero-width anchors keep siblings
		{`^name = `, "name = "},                      // line anchor
		{`foo|bar`, ""},                              // alternation: nothing required
		{`(?i)foo`, ""},                              // case folding: literal not exact
		{`a.+bcd`, "bcd"},                            // longest required literal wins
		{`x(yz)+`, "yz"},                             // plus: child required at least once
		{`Get(Foo|Bar)`, "Get"},                      // required prefix, optional tail
		{`[Tt]oken`, "oken"},                         // class breaks the head, not the tail
		{`colou?r`, "colo"},                          // optional char ends the run
		{`a*`, ""},                                   // possibly-empty match
		{`TODO(:.*)?`, "TODO"},                       // optional group ignored
		{`(?s)first.*last`, "first"},                 // dotall still concatenates
		{`\d+`, ""},                                  // no literal at all
		{fmt.Sprintf(`%c`, 'é') + `tat`, "état"},     // multibyte literals survive
	}
	for _, c := range cases {
		re, err := compilePattern(c.expr, true, false)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(newLineMatcher(re).required); got != c.want {
			t.Errorf("requiredLiteral(%q) = %q, want %q", c.expr, got, c.want)
		}
	}
}

// TestSearchContentLineAnchorSemantics pins per-LINE regex semantics: ^ anchors
// to each line, exactly as if every line were matched on its own — not to the
// start of the file. The fast path must not change this.
func TestSearchContentLineAnchorSemantics(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "f.txt", "foo bar\nbar foo\nbarista\n")

	got, err := e.SearchContent(ctx, wt, `^bar`, ContentSearchOpts{Regex: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want the two ^bar lines, got %d: %+v", len(got), got)
	}
	if got[0].Line != 2 || got[1].Line != 3 {
		t.Fatalf("want lines 2 and 3, got %d and %d", got[0].Line, got[1].Line)
	}
}

// TestSearchContentCountsLineOncePerLine pins meta.Total as a count of matching
// LINES, not occurrences: three hits on one line are one match.
func TestSearchContentCountsLineOncePerLine(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	writeFile(t, wt, "f.txt", "aa aa aa\nnothing\naa aa\n")

	_, meta, err := e.SearchContentWithMeta(ctx, wt, "aa", ContentSearchOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if meta.Total != 2 {
		t.Fatalf("want Total=2 (two matching lines), got %d", meta.Total)
	}
}

// TestSearchContentDeterministicOrderAcrossManyFiles pins the result order the
// parallel scan must preserve: hand-written files first, then generated, each
// bucket in sorted-path order — identical run to run.
func TestSearchContentDeterministicOrderAcrossManyFiles(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()
	var hand []string
	for i := range 24 {
		p := fmt.Sprintf("src/d%02d/f%02d.txt", i%6, i)
		writeFile(t, wt, p, "needle here\n")
		hand = append(hand, p)
	}
	writeFile(t, wt, "gen/api.generated.cs", "needle here\n")
	sort.Strings(hand)

	for run := range 3 {
		got, err := e.SearchContent(ctx, wt, "needle", ContentSearchOpts{Limit: 100})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(hand)+1 {
			t.Fatalf("run %d: want %d matches, got %d", run, len(hand)+1, len(got))
		}
		for i, p := range hand {
			if got[i].Path != p {
				t.Fatalf("run %d: position %d: want %s, got %s", run, i, p, got[i].Path)
			}
		}
		if last := got[len(got)-1].Path; last != "gen/api.generated.cs" {
			t.Fatalf("run %d: generated file must sort last, got %s", run, last)
		}
	}
}

// Search common and absent identifiers with the same result budget. Each
// file has more matches than a page and many candidate symbol ranges.
func BenchmarkSearchContent(b *testing.B) {
	e := newTestEngine(b)
	wt := b.TempDir()
	const files, declarations = 256, 32
	for i := range files {
		var src strings.Builder
		src.WriteString("package example\n")
		for j := range declarations {
			_, _ = fmt.Fprintf(&src, "func Reader%d_%d() string { return \"CommonTerm\" }\n", i, j)
		}
		if err := os.WriteFile(filepath.Join(wt, fmt.Sprintf("file%d.go", i)), []byte(src.String()), 0o600); err != nil {
			b.Fatal(err)
		}
	}
	if err := e.Reconcile(b.Context(), wt, FSSource{Root: wt}); err != nil {
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name, query string
		regex       bool
		total       int
	}{
		{"common", "CommonTerm", false, files * declarations},
		{"regex", `(?i)\bcommonterm\b`, true, files * declarations},
		{"absent", "UnknownIdentifier", false, 0},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			opts := ContentSearchOpts{Language: "go", Limit: 10, Regex: tc.regex}
			for b.Loop() {
				m, meta, err := e.SearchContentWithMeta(b.Context(), wt, tc.query, opts)
				if err != nil || meta.Total != tc.total || len(m) != min(tc.total, opts.Limit) || len(m) > 0 && m[0].Symbol == "" {
					b.Fatalf("search: %d hits, %+v, %v", len(m), meta, err)
				}
			}
		})
	}
}

func TestSearchContentDeepPagesKeepCountsOrderAndSymbols(t *testing.T) {
	e, wt := newTestEngine(t), t.TempDir()
	const files = 145
	for i := range files {
		writeFile(t, wt, fmt.Sprintf("src/file%03d.go", i), fmt.Sprintf(
			"package example\nfunc Read%d() {\n// term\n// term\n// term\n}\n", i))
	}
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ offset, limit int }{{0, 1}, {5, 2}, {125, 140}, {289, 2}, {350, 10}} {
		rows, meta, err := e.SearchContentWithMeta(t.Context(), wt, "term", ContentSearchOpts{
			Language: "go", MaxPerFile: 2, Offset: tc.offset, Limit: tc.limit,
		})
		if err != nil || meta.Total != files*3 || !meta.PerFileCapped || len(rows) != max(0, min(tc.limit, files*2-tc.offset)) {
			t.Fatalf("page %+v got %d lines, %+v, %v", tc, len(rows), meta, err)
		}
		for j, row := range rows {
			n := tc.offset + j
			if row.Path != fmt.Sprintf("src/file%03d.go", n/2) || row.Line != 3+n%2 || row.Symbol != fmt.Sprintf("Read%d", n/2) {
				t.Fatalf("row %d: %+v", n, row)
			}
		}
	}
}

func TestSearchContentReportsSymbolReadFailure(t *testing.T) {
	e, wt := newTestEngine(t), t.TempDir()
	writeFile(t, wt, "file.txt", "needle\n")
	if _, err := e.st.DB.Exec("DROP TABLE nodes"); err != nil {
		t.Fatal(err)
	}
	if _, err := e.SearchContent(t.Context(), wt, "needle", ContentSearchOpts{}); err == nil {
		t.Error("symbol lookup failure was silently treated as no matches")
	}
	rows, err := e.SearchContent(t.Context(), wt, "needle", ContentSearchOpts{NoSymbols: true})
	if err != nil || len(rows) != 1 {
		t.Fatalf("unannotated search: %+v, %v", rows, err)
	}
}

type failingWorktree map[string]error

func (f failingWorktree) open(path string) (sourceFile, int64, error) {
	return nil, 0, f[path]
}

func (f failingWorktree) Close() error { return nil }

func TestContentSearchReportsUnreadableFiles(t *testing.T) {
	root := failingWorktree{"restricted": fs.ErrPermission, "gone": fs.ErrNotExist, "link": fs.ErrInvalid}
	re, err := compilePattern("needle", false, false)
	if err != nil {
		t.Fatal(err)
	}
	opts := ContentSearchOpts{MaxPerFile: 2, Limit: 3}
	scans := scanContent(t.Context(), root, []string{"restricted", "gone", "link"}, newLineMatcher(re), opts)
	_, meta := contentPage(scans, opts)
	if meta.Unreadable != 1 || !strings.Contains(meta.ReadWarning(), "could not be read") {
		t.Fatalf("read failures = %+v, %q", meta, meta.ReadWarning())
	}
}
