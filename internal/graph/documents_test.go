package graph

import (
	"slices"
	"strings"
	"testing"
)

func TestDocumentationVocabulary(t *testing.T) {
	tests := []struct{ lang, before, code, want, reject string }{
		{"go", "// Do not attach this.\n\n// Drain queued payments.\n// A second line.\n\t", "func Flush() {}", "payments second", "attach"},
		{"rust", "/// Recharge the battery.\n", "fn run() {}", "battery", ""},
		{"java", "/** Return a preferred currency. */\n", "int read() {}", "currency", ""},
		{"javascript", "/**\n * Open the mailbox.\n */\n", "function read() {}", "mailbox", ""},
		{"python", "# unrelated\n", "def flush(data):\n    \"\"\"Drain the outbound queue.\"\"\"\n    pass", "outbound queue", "unrelated"},
		{"python", "", "def flush(data):\n    value = 'private'\n    print(value)", "", "private"},
		{"csharp", "/// <summary>Fetch cached orders.</summary>\r\n", "[Audit] public int Read() => 3;", "cached orders", ""},
		{"go", "// Nothing below\n\n", "func Flush() {}", "", "nothing"},
		{"go", "// Other declaration\nfunc A(){}; ", "func B() {}", "", "other"},
	}
	for _, tc := range tests {
		t.Run(tc.lang, func(t *testing.T) {
			src := []byte(tc.before + tc.code)
			words := strings.Fields(docTerms(src, uint(len(tc.before)), uint(len(src)), tc.lang))
			for _, word := range strings.Fields(tc.want) {
				if !slices.Contains(words, word) {
					t.Errorf("%v missing %q", words, word)
				}
			}
			if slices.Contains(words, tc.reject) {
				t.Errorf("unexpected %q in %v", tc.reject, words)
			}
		})
	}

	key := "sk-proj-" + strings.Repeat("x", 40)
	s := "// " + key + "\n"
	if got := docTerms([]byte(s), uint(len(s)), uint(len(s)), "go"); got != "" {
		t.Fatal("documentation marked as sensitive was indexed")
	}
	if got := declarationTerms(`func Code() string { return "private" }`); strings.Contains(got, "private") {
		t.Fatalf("included body words %q", got)
	}
}

func TestStemmedIndexRefreshesDocumentationForKeptNodes(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	index := func(version int64, comment, arg string) string {
		t.Helper()
		src := []byte("package accounts\n// " + comment + "\nfunc Handle(" + arg + " int) {}\n")
		if err := e.IndexFile(ctx, "/wt", "payments/account.go", src, version, int64(len(src))); err != nil {
			t.Fatal(err)
		}
		var id string
		if err := e.st.DB.QueryRow(`SELECT id FROM nodes WHERE name='Handle'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	check := func(term string, want int) {
		t.Helper()
		var count int
		if err := e.st.DB.QueryRow(`SELECT count(*) FROM nodes_fts_stem WHERE nodes_fts_stem MATCH ?`, term).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != want {
			t.Errorf("%q matched %d rows, want %d", term, count, want)
		}
	}
	id := index(1, "Recharge the balance", "cents")
	check("documentation:recharging", 1)
	if index(2, "Debit the balance", "cents") != id {
		t.Fatal("comment edit replaced node")
	}
	check("documentation:recharge", 0)
	check("documentation:debit", 1)
	if index(3, "Debit the balance", "units") != id {
		t.Fatal("parameter edit replaced node")
	}
	check("declaration:cents", 0)
	check("declaration:units", 1)
	check("location:payments", 1)
	check("name:Handle", 1)
	if err := e.Reconcile(ctx, "/wt", memSource{}); err != nil {
		t.Fatal(err)
	}
	check("documentation:debit", 0)
}

func BenchmarkIndexTerms(b *testing.B) {
	b.Run("qualifiedName", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			ftsText("Shop.V2.HTTPClient.OpenPendingOrdersAsync")
		}
	})
	b.Run("declaration", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			declarationTerms("public Task<OrderDTO[]> GetPendingOrdersAsync(UserID id, CancellationToken cancellationToken)")
		}
	})
}
