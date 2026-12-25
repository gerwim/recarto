package graph

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

func BenchmarkCaseFoldSearch(b *testing.B) {
	const code = "public override Task GetItems(string accountId, CancellationToken token)\n" +
		"    => db.Accounts.FilterById(accountId).ToListAsync(token); // check α\n"
	const repeats = 1024
	data := []byte(strings.Repeat(code, repeats))
	for _, tc := range []struct {
		name, expr string
		total      int
	}{
		{"common", `(?i)cancellationtoken`, repeats},
		{"absent", `(?i)recarto`, 0},
		{"special", `(?i)tasks`, 0},
		{"word", `\bpublic\b`, repeats},
		{"foldedWord", `(?i)\bgetitems\b`, repeats},
	} {
		b.Run(tc.name, func(b *testing.B) {
			re, err := compilePattern(tc.expr, true, false)
			if err != nil {
				b.Fatal(err)
			}
			m := newLineMatcher(re)
			b.SetBytes(int64(len(data)))
			b.ReportAllocs()
			for b.Loop() {
				var got int
				if m.possible(data) {
					got = scanLines(b.Context(), m, "fixture", data, 10, true).total
				}
				if got != tc.total {
					b.Fatalf("count %d, want %d", got, tc.total)
				}
			}
		})
	}
}

func TestShortSearchConformsToRegexp(t *testing.T) {
	terms := []string{
		`(?i)sk`, `(?i)\bsk\b`, `(?i)SS`, `\bSK\b`, `\b0_x\b`,
		`(?i)k`, `(?i)k\.`, `(?i)\ba-a\b`, `(?i)\bfoo\b`,
		"(?i)" + strings.Repeat("a", 64),
	}
	for _, expr := range terms {
		re := regexp.MustCompile(expr)
		m := newLineMatcher(re)
		if m.short == nil {
			t.Errorf("missing accelerator for %q", expr)
		}
		for _, line := range []string{
			"ſK followed by sk", "ſs SS", "_SK. sk", "k.K.", "\xc5k\xffz", "ſk.K",
			"0_xfoo 0_x", "0_x_0_x0_x", "λfooβ", "foo1 Foo", "-FoO_", "a-a-a",
			"X" + strings.Repeat("a", 65), "éSK€", "",
		} {
			checkLineMatch(t, m, []byte(line))
		}
	}
	for _, expr := range []string{`(?i)\b-foo\b`, `(?i)é`, `(?i)k|s`, `(?i)^foo`, "a", "(?i)" + strings.Repeat("a", 65)} {
		if newLineMatcher(regexp.MustCompile(expr)).short != nil {
			t.Errorf("unexpected accelerator for %q", expr)
		}
	}
}

func checkLineMatch(t *testing.T, m lineMatcher, line []byte) {
	t.Helper()
	want := m.re.FindIndex(line)
	start, end, found := m.find(line, true, 0)
	_, _, counted := m.find(line, false, 0)
	if counted != found || found != (want != nil) || found && (start != want[0] || end != want[1] || !m.possible(line)) {
		t.Fatalf("%q on %q: [%d,%d) found %v counted %v, regexp %v", m.re, line, start, end, found, counted, want)
	}
}

func FuzzLiteralSearch(f *testing.F) {
	for _, term := range []string{"s", "sk", "K", "a-a", ".", "α", "ς", "�", strings.Repeat("_k", 32)} {
		f.Add(term, []byte("ſK sk. "+term), true, true)
		f.Add(term, []byte("_x a-a-a "+term), false, false)
	}
	f.Fuzz(func(t *testing.T, term string, data []byte, word, fold bool) {
		if len(term) > 256 || len(data) > 4096 || !utf8.ValidString(term) {
			t.Skip()
		}
		expr := regexp.QuoteMeta(term)
		if word {
			expr = `\b` + expr + `\b`
		}
		if fold {
			expr = "(?i)" + expr
		}
		re, err := regexp.Compile(expr)
		if err != nil {
			t.Fatal(err)
		}
		m := newLineMatcher(re)
		checkLineMatch(t, m, data)
		data = append(bytes.Clone(data), ' ')
		data = append(data, term...)
		checkLineMatch(t, m, data)
	})
}
