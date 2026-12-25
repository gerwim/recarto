package graph

import (
	"slices"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/parse"
)

func TestDocumentationVocabulary(t *testing.T) {
	tests := []struct{ lang, before, code, want, reject string }{
		{"go", "// Do not attach this.\n\n// Drain queued payments.\n// A second line.\n\t", "func Flush() {}", "payments second", "attach"},
		{"rust", "/// Recharge the battery.\n", "fn run() {}", "battery", ""},
		{"java", "/** Return a preferred currency. */\n", "int read() {}", "currency", ""},
		{"javascript", "/**\n * Open the mailbox.\n */\n", "function read() {}", "mailbox", ""},
		{"csharp", "/// <summary>Fetch cached orders.</summary>\r\n", "[Audit] public int Read() => 3;", "cached orders", ""},
		{"go", "// Nothing below\n\n", "func Flush() {}", "", "nothing"},
		{"go", "// Other declaration\nfunc A(){}; ", "func B() {}", "", "other"},
	}
	for _, tc := range tests {
		t.Run(tc.lang, func(t *testing.T) {
			src := []byte(tc.before + tc.code)
			words := strings.Fields(docTerms(src, &parse.Symbol{StartByte: uint(len(tc.before)), EndByte: uint(len(src))}, tc.lang))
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
	if got := documentationWords(precedingComment([]byte(s), "go")); got != "" {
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

func TestDocumentationPrefersTheBeginningOfLongComments(t *testing.T) {
	body := strings.Repeat("More words describing the platform.\n", 140)
	for _, tc := range []struct{ lang, block string }{
		{"rust", "/// Zips two iterators into pairs.\n/// " + strings.ReplaceAll(body, "\n", "\n/// ") + "exampleonly\n"},
		{"java", "/** Zips two iterators into pairs.\n" + body + "exampleonly */\n"},
		{"python", "# Zips two iterators into pairs.\n# " + strings.ReplaceAll(body, "\n", "\n# ") + "exampleonly\n"},
	} {
		src := []byte(tc.block)
		doc := documentationWords(precedingComment(src, tc.lang))
		if !strings.HasPrefix(doc, "zips two iterators into pairs") || strings.Contains(doc, "exampleonly") {
			t.Errorf("%s indexed the wrong end of a comment: %q", tc.lang, doc)
		}
	}
}

func TestLanguageSpecificComments(t *testing.T) {
	for _, tc := range []struct{ lang, block, want string }{
		{"c", "#include <engine.h>\n", ""},
		{"csharp", "#region Checkout\n", ""},
		{"go", "--count\n", ""},
		{"javascript", "--remaining;\n", ""},
		{"csharp", "int i = 0; /* previous statement */\n", ""},
		{"erlang", "%% Release resources\n", "release resources"},
		{"lua", "-- Release resources\n", "release resources"},
		{"ocaml", "(** Release resources *)\n", "release resources"},
		{"haskell", "{- Release resources -}\n", "release resources"},
		{"powershell", "<# Release resources #>\n", "release resources"},
		{"php", "# Release resources\n", "release resources"},
		{"sql", "-- Release resources\r\n  ", "release resources"},
	} {
		src := []byte(tc.block)
		if got := documentationWords(precedingComment(src, tc.lang)); got != tc.want {
			t.Errorf("%s %q returned %q, want %q", tc.lang, tc.block, got, tc.want)
		}
	}
}

func TestPythonDocstringIsTheFirstStatement(t *testing.T) {
	e := newTestEngine(t)
	indexGo(t, e, "accounts.py", `
class Wallet: 'Collect purchases'

# Unrelated introduction
@logged("trace")
async def settle(
    account: str,
):  # details
    # another note
    r"""Settle outstanding invoices."""
    return account

def join():
    ("Combine "
     "pending credits")
    pass

def nested(): # body begins below
    if active:
        """nested block"""
    pass

def late():
    total = 0
    """not a docstring"""

def formatted(): f"formatted {customer}"
def literal(): b"private bytes"
def pair(): "unrelated", "tuple"
def simple():
    """Drain the outbound queue."""
    pass

def hidden():
    value = 'private'
    print(value)
`)
	for name, want := range map[string]string{
		"Wallet": "collect purchases", "settle": "settle outstanding invoices", "join": "combine pending credits",
		"simple": "drain the outbound queue", "hidden": "", "late": "", "nested": "", "formatted": "", "literal": "", "pair": "",
	} {
		var terms string
		err := e.st.DB.QueryRowContext(t.Context(), `SELECT coalesce(t.documentation,'') FROM nodes_fts_stem t
			JOIN nodes n ON n.id=t.node_id WHERE n.name=?`, name).Scan(&terms)
		if err != nil || terms != want {
			t.Errorf("%s returned %q, %v, want %q", name, terms, err, want)
		}
	}
}

func TestChangedTokenization(t *testing.T) {
	for _, tc := range []struct {
		path, content string
		want          bool
	}{
		{"store.go", "func LoadIDs() {}", true},
		{"client.rs", "/// Open URLs.\nfn show() {}", true},
		{"a.py", "def print_urls():\n    \"\"\"Show ÉUs.\"\"\"", true},
		{"src/CPUs/list.js", "class Page {}", true},
		{"api.ts", "class HTTPServer { isReady: boolean }", false},
	} {
		if got := changedTokenization([]byte(tc.content), tc.path); got != tc.want {
			t.Errorf("%s reparse = %t, want %t", tc.path, got, tc.want)
		}
	}
}

// A post-edit hook can rewrite a file before the first full reconcile
// with the new tokenizer. A surviving name still needs new FTS terms.
func TestPendingSearchTermsRefreshOnEdit(t *testing.T) {
	e := newTestEngine(t)
	put := func(text string, mtime int64) {
		t.Helper()
		if err := e.IndexFile(t.Context(), "/a", "codec.go", []byte(text), mtime, int64(len(text))); err != nil {
			t.Fatal(err)
		}
	}
	put("package p\nfunc GetURLs() {}", 1)
	if _, err := e.st.DB.Exec(`UPDATE files SET refresh_terms=1; UPDATE nodes_fts SET name='geturls get ur ls';`); err != nil {
		t.Fatal(err)
	}
	put("package p\n// Read URLs.\nfunc GetURLs() {}", 2)
	var matches int
	err := e.st.DB.QueryRow(`SELECT COUNT(*) FROM nodes_fts t JOIN nodes n ON n.id=t.node_id
		JOIN files f ON f.id=n.file_id WHERE f.refresh_terms=0 AND nodes_fts MATCH 'name:urls'`).Scan(&matches)
	if err != nil || matches != 1 {
		t.Fatalf("updated name matches = %d, want 1: %v", matches, err)
	}
}

func TestParserRefreshSkipsUnaffectedDeclarations(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"display.ts": []byte("export function show() { return format() }"),
		"flow.js":    []byte("// @flow\nexport function set<T>(x:T){ return x }"),
		"wrapped.ts": []byte("const apply = wrap(function* () { yield next() })"),
	})
	// A real rewrite updates body hashes and edge rows. Abort if it
	// touches a plain function with no new grammar constructs.
	_, err := e.st.DB.Exec(`UPDATE files SET reparse=1;
        UPDATE nodes SET body_hash='old' WHERE name IN ('set','apply');
        CREATE TRIGGER unchanged BEFORE UPDATE ON nodes WHEN old.name='show'
            BEGIN SELECT RAISE(ABORT,'rewriting an unchanged method'); END;`)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"SELECT count(*) FROM files WHERE reparse<>0",
		"SELECT count(*) FROM nodes WHERE body_hash='old'",
		"SELECT count(*) FROM graph_deltas",
	} {
		var n int
		if err := e.st.DB.QueryRow(q).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d (%v)", q, n, err)
		}
	}
}

func TestLoopRefreshRestoresMissingDefinitions(t *testing.T) {
	e := newTestEngine(t)
	wt := t.TempDir()
	src := memSource{files: map[string]string{
		"drive.c":    "/* old parser lost these definitions */",
		"control.cc": "int stay() { do { run(); } while (p); return 0; }",
	}}
	if err := e.Reconcile(t.Context(), wt, src); err != nil {
		t.Fatal(err)
	}
	// Simulate an existing, incomplete parse with a matching content hash.
	src.files["drive.c"] = "int drive() { do { run(); } until_ready(p); return 1; }\nint step() { return drive(); }"
	_, err := e.st.DB.Exec(`UPDATE files SET reparse=2;
		UPDATE files SET content_hash=?, size=? WHERE path='drive.c';
		CREATE TRIGGER keep_control BEFORE UPDATE OF source_rowid ON files WHEN old.path='control.cc'
		BEGIN SELECT RAISE(ABORT,'rewriting an ordinary loop'); END;`,
		sha256hex([]byte(src.files["drive.c"])), len(src.files["drive.c"]))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(t.Context(), wt, src); err != nil {
		t.Fatal(err)
	}
	for q, want := range map[string]int{
		"SELECT count(*) FROM files WHERE reparse<>0":                                                                             0,
		"SELECT count(*) FROM nodes WHERE name IN ('drive','step','stay')":                                                        3,
		"SELECT count(*) FROM edges WHERE kind='calls' AND dst_name='until_ready'":                                                1,
		"SELECT count(*) FROM edges e JOIN nodes n ON e.src_node_id=n.id WHERE n.name='step' AND e.dst_name='drive' AND e.line=2": 1,
	} {
		var n int
		if err := e.st.DB.QueryRow(q).Scan(&n); err != nil || n != want {
			t.Errorf("%s: %d, want %d (%v)", q, n, want, err)
		}
	}
}

func TestHeaderRefreshRestoresTemplateAndCaller(t *testing.T) {
	for _, reason := range []int{2, 6} {
		e := newTestEngine(t)
		wt := t.TempDir()
		src := memSource{files: map[string]string{
			"range.h":  "/* earlier parse lost the template */",
			"list.hpp": "/* earlier parse lost the class */",
			"base.hpp": "struct Unchanged {};",
			"call.cpp": "#include \"range.h\"\nint load() { return clamp(3); }",
			"other.h":  "/* template reference */\nint stay(void);",
		}}
		reconcile := func() {
			t.Helper()
			if err := e.Reconcile(t.Context(), wt, src); err != nil {
				t.Fatal(err)
			}
		}
		reconcile()
		// A store awaiting loop recovery must pick up the newer header
		// fix too, even though its source contains no loop macros.
		const header = "#define SDK_API\nSDK_API void init();\n" +
			"template <typename T> T clamp(T x) { return x; }\n"
		const list = "#define LIB_API\nLIB_API\n" +
			"template<typename T> struct List { void sort() { if (A<T>::x && !B::done()) { return; } } };\n"
		src.files["range.h"] = header
		src.files["list.hpp"] = list
		for _, path := range []string{"range.h", "list.hpp"} {
			b := []byte(src.files[path])
			if _, err := e.st.DB.Exec(`UPDATE files SET reparse=?,content_hash=?,size=? WHERE path=?`,
				reason, sha256hex(b), len(b), path); err != nil {
				t.Fatal(err)
			}
		}
		_, err := e.st.DB.Exec(`UPDATE files SET reparse=6 WHERE path IN ('other.h','base.hpp');
			CREATE TRIGGER keep_control BEFORE UPDATE OF source_rowid ON files WHEN old.path IN ('other.h','base.hpp')
			BEGIN SELECT RAISE(ABORT,'rewriting an unchanged header'); END;`)
		if err != nil {
			t.Fatal(err)
		}
		reconcile()
		check := func(q string, want int) {
			t.Helper()
			var n int
			if err := e.st.DB.QueryRow(q).Scan(&n); err != nil || n != want {
				t.Errorf("reason %d: %s: %d, want %d (%v)", reason, q, n, want, err)
			}
		}
		const links = "SELECT count(*) FROM edges e JOIN nodes n ON n.id=e.dst_node_id WHERE e.kind='calls' AND n.name='clamp'"
		check("SELECT count(*) FROM files WHERE reparse<>0", 0)
		check("SELECT count(*) FROM files WHERE path='range.h' AND language='cpp'", 1)
		check("SELECT count(*) FROM nodes WHERE qualified_name='List.sort'", 1)
		check("SELECT count(*) FROM graph_deltas", 0)
		check(links, 1)
		src.files["range.h"] = strings.Replace(header, "clamp", "clamp_long", 1)
		reconcile()
		check(links, 0)
		src.files["range.h"] = header
		reconcile()
		check(links, 1)
	}
}
