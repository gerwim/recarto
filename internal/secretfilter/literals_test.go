package secretfilter

import (
	"reflect"
	"regexp"
	"regexp/syntax"
	"strings"
	"testing"
)

func TestRequiredLiterals(t *testing.T) {
	for _, test := range []struct {
		pattern string
		match   string
		maySkip bool
	}{
		{`\b(foo|bar)\b`, "bar", true},
		{`(?i)(?:^|[^A-Z])([a-z]+)?Token`, "!AtOkEn", true},
		{`(?:token|x?)`, "", false},
		{`(?i)(?:[A-Z]+|encoded)`, "ABC", false},
		{`(?:key)+\d+`, "key8", true},
		{`[A-Z0-9]+`, "H1234", false},
		{`(ab)?cd`, "cd", true},
		{`(?i)ſ`, "s", true},
	} {
		tree, err := syntax.Parse(test.pattern, syntax.Perl)
		if err != nil {
			t.Fatal(err)
		}
		words := literals(tree)
		if len(words) != 0 && !test.maySkip {
			t.Errorf("%s unexpectedly required %q", test.pattern, words)
		}
		if !regexp.MustCompile(test.pattern).MatchString(test.match) {
			t.Fatal("invalid case")
		}
		found := len(words) == 0
		for _, w := range words {
			found = found || strings.Contains(strings.ToLower(test.match), w)
		}
		if !found {
			t.Errorf("%s would skip a match (%q)", test.pattern, words)
		}
	}
	if !foldASCII("ordinary code").possible(regexp.MustCompile("new-rule")) || foldASCII("é") != "" {
		t.Error("shortcut must fall back on unknown rules and non-ASCII input")
	}
}

func FuzzCredentialScanParity(f *testing.F) {
	for _, text := range []string{
		"",
		"Authorization: Basic dXNlcjpzdXBlcnNlY3JldA==",
		"Authorization: Bearer " + strings.Repeat("Z", 36),
		"ghp_" + strings.Repeat("a", 36),
		"AKIA" + strings.Repeat("B", 16),
		"-----BEGIN OPENSSH PRIVATE KEY-----",
		"dbPaSSWord = \"vP93dgU8rSXA2xZlJ8\"",
		"\u017fecret: value",
		"test://u:Zy41ifnM2@db.internal/",
		"api_\u212aey: \"hI8yw6N3bmu3xEkANx\"",
		"func Main() { return nil }",
	} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		want := scanText("body", text, "")
		got := CheckText("body", text)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("detector disagreement: %v / %v", got, want)
		}
	})
}

func BenchmarkCredentialScan(b *testing.B) {
	text := strings.Repeat("func Update(order Order) bool { if order.Active { return Commit(order) }; return false }\n", 40)
	b.Run("original", func(b *testing.B) {
		for b.Loop() {
			if err := scanText("body", text, ""); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("filtered", func(b *testing.B) {
		for b.Loop() {
			if err := CheckText("body", text); err != nil {
				b.Fatal(err)
			}
		}
	})
}
