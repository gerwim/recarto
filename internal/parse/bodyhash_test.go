package parse

import (
	"regexp"
	"strings"
	"testing"
)

var hex16Re = regexp.MustCompile(`^[0-9a-f]{16}$`)

func parseOneSymbol(t *testing.T, r *Registry, lang, path, src, name string) string {
	t.Helper()
	res, err := r.ParseFile(lang, path, []byte(src))
	if err != nil {
		t.Fatalf("ParseFile(%s, %s): %v", lang, path, err)
	}
	for _, s := range res.Symbols {
		if s.Name == name {
			if !hex16Re.MatchString(s.BodyHash) {
				t.Fatalf("%s %s BodyHash = %q, want 16 lowercase hex chars", lang, name, s.BodyHash)
			}
			return s.BodyHash
		}
	}
	t.Fatalf("%s symbol %q not found in %v", lang, name, res.Symbols)
	return ""
}

func checkBodyHashPair(t *testing.T, r *Registry, lang, path, sym, srcA, srcB string, wantEqual bool) {
	t.Helper()
	ha := parseOneSymbol(t, r, lang, path, srcA, sym)
	hb := parseOneSymbol(t, r, lang, path, srcB, sym)
	if wantEqual && ha != hb {
		t.Errorf("%s: expected equal hashes, got %s != %s", lang, ha, hb)
	}
	if !wantEqual && ha == hb {
		t.Errorf("%s: expected distinct hashes for %q vs %q, both %s", lang, srcA, srcB, ha)
	}
}

func TestBodyHashFormattingInertVsLogicAcrossLanguages(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	for _, tc := range []struct {
		lang, path, sym, base, formatted, edited string
	}{
		{
			"go", "a.go", "Add",
			"package p\nfunc Add(a int, b int) int {\n\treturn a + b\n}\n",
			"package p\r\n// leading\r\nfunc Add(a  int ,  b int )  int {\r\n\t// comment\r\n\r\n\treturn a+b   \r\n}\r\n",
			"package p\nfunc Add(a int, b int) int {\n\treturn a - b\n}\n",
		},
		{
			"csharp", "A.cs", "Add",
			"class C { int Add(int a, int b) { return a + b; } }",
			"class C {\r\n  /// <summary>doc</summary>\r\n  int Add( int a , int b )\r\n  {\r\n    /* c */ return a+b ;  \r\n  }\r\n}",
			"class C { int Add(int a, int b) { return a * b; } }",
		},
		{
			"typescript", "a.ts", "add",
			"function add(a: number, b: number): number { return a + b; }",
			"// c\r\nfunction add( a : number , b : number ) : number {\r\n\r\n  return a+b ; // trailing\r\n}",
			"function add(a: number, b: number): number { return a - b; }",
		},
		{
			"tsx", "a.tsx", "Card",
			"function Card(n: string) { return <div>{n}</div>; }",
			"function Card( n : string ) {\r\n  // c\r\n  return <div>{ n }</div> ;\r\n}",
			"function Card(n: string) { return <span>{n}</span>; }",
		},
		{
			"javascript", "a.js", "add",
			"function add(a, b) { return a + b; }",
			"/* block */\r\nfunction add( a , b ) {\r\n  return a+b ;  \r\n}",
			"function add(a, b) { return a * b; }",
		},
		{
			"rust", "a.rs", "add",
			"#[inline]\nfn add(a: i32, b: i32) -> i32 { a + b }",
			"#[inline]\r\n// doc\r\nfn add( a : i32 , b : i32 ) -> i32 {\r\n  /* c */ a+b\r\n}",
			"#[inline]\nfn add(a: i32, b: i32) -> i32 { a - b }",
		},
		{
			"python", "a.py", "add",
			"def add(a, b):\n    return a + b\n",
			"def add( a , b ):\r\n  # comment\r\n\r\n  return a+b  \r\n",
			"def add(a, b):\n    return a - b\n",
		},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			checkBodyHashPair(t, r, tc.lang, tc.path, tc.sym, tc.base, tc.formatted, true)
			checkBodyHashPair(t, r, tc.lang, tc.path, tc.sym, tc.base, tc.edited, false)
		})
	}
}

func TestBodyHashPreservesLiteralsAndCommentText(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	check := func(name, lang, path, sym, a, b string) {
		t.Helper()
		t.Run(name, func(t *testing.T) {
			checkBodyHashPair(t, r, lang, path, sym, a, b, false)
		})
	}
	check("go_string_space", "go", "a.go", "F", `package p; func F() string { return "a b" }`, `package p; func F() string { return "a  b" }`)
	check("go_raw_string_indent", "go", "a.go", "F", "package p; func F() string { return `\n  x\n` }", "package p; func F() string { return `\n    x\n` }")
	check("go_comment_in_string", "go", "a.go", "F", `package p; func F() string { return "// not a comment" }`, `package p; func F() string { return "// different" }`)
	check("ts_template_literal_space", "typescript", "a.ts", "f", "function f(x: string) { return `a ${x} b`; }", "function f(x: string) { return `a  ${x} b`; }")
	check("csharp_verbatim_string", "csharp", "A.cs", "F", "class C { string F() => @\"a\n  b\"; }", "class C { string F() => @\"a\n    b\"; }")
	check("rust_raw_string", "rust", "a.rs", "f", `fn f() -> &'static str { r#"a b"# }`, `fn f() -> &'static str { r#"a  b"# }`)
	check("python_comment_in_string", "python", "a.py", "f", "def f():\n    return '# not a comment'\n", "def f():\n    return '# other'\n")
}

func TestBodyHashJSXTextSemantics(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Same-line whitespace-only jsx_text must be preserved.
	h1 := parseOneSymbol(t, r, "tsx", "a.tsx", `function S() { return <pre> </pre>; }`, "S")
	h2 := parseOneSymbol(t, r, "tsx", "a.tsx", `function S() { return <pre>  </pre>; }`, "S")
	if h1 == h2 {
		t.Errorf("same-line JSX whitespace collapsed: %s == %s", h1, h2)
	}

	// Non-whitespace JSX text spacing must be preserved.
	t1 := parseOneSymbol(t, r, "tsx", "a.tsx", `function S() { return <span>hello world</span>; }`, "S")
	t2 := parseOneSymbol(t, r, "tsx", "a.tsx", `function S() { return <span>hello  world</span>; }`, "S")
	if t1 == t2 {
		t.Errorf("non-whitespace JSX text spacing collapsed: %s == %s", t1, t2)
	}

	// Multiline whitespace-only inter-tag indentation/CRLF must be ignored.
	m1 := parseOneSymbol(t, r, "tsx", "a.tsx", "function S() {\n  return <div>\n    <span>hi</span>\n  </div>;\n}", "S")
	m2 := parseOneSymbol(t, r, "tsx", "a.tsx", "function S() {\r\n  return <div>\r\n      <span>hi</span>\r\n  </div>;\r\n}", "S")
	if m1 != m2 {
		t.Errorf("inter-tag multiline JSX indentation changed hash: %s != %s", m1, m2)
	}
}

func TestBodyHashInterpolationsAndPythonFStrings(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Ordinary interpolation spacing ignored across JS/TS/C#/Python.
	same := []struct {
		name, lang, path, sym, a, b string
	}{
		{
			name: "ts_interp_spacing", lang: "typescript", path: "a.ts", sym: "f",
			a: "function f(x: number) { return `v=${x+1}`; }",
			b: "function f(x: number) { return `v=${ x + 1 }`; }",
		},
		{
			name: "csharp_interp_spacing", lang: "csharp", path: "A.cs", sym: "F",
			a: `class C { string F(int x) => $"v={x+1}"; }`,
			b: `class C { string F(int x) => $"v={ x + 1 }"; }`,
		},
		{
			name: "py_interp_spacing", lang: "python", path: "a.py", sym: "f",
			a: `def f(x): return f"{x+1}"`,
			b: `def f(x): return f"{ x + 1 }"`,
		},
		{
			name: "py_nested_format_expr_spacing", lang: "python", path: "a.py", sym: "f",
			a: `def f(x, w): return f"{x:{w+1}}"`,
			b: `def f(x, w): return f"{x:{ w + 1 }}"`,
		},
		{
			name: "py_debug_with_nested_ordinary_format_expr", lang: "python", path: "a.py", sym: "f",
			a: `def f(x, w): return f"{x = :{w+1}}"`,
			b: `def f(x, w): return f"{x = :{ w + 1 }}"`,
		},
	}
	for _, tc := range same {
		t.Run(tc.name, func(t *testing.T) {
			ha := parseOneSymbol(t, r, tc.lang, tc.path, tc.a, tc.sym)
			hb := parseOneSymbol(t, r, tc.lang, tc.path, tc.b, tc.sym)
			if ha != hb {
				t.Errorf("%s: expected equal hashes, got %s != %s", tc.name, ha, hb)
			}
		})
	}

	// Debug f-strings and literal format specifier spacing must remain distinguishable.
	diff := []struct {
		name, a, b string
	}{
		{name: "py_debug_eq", a: `def f(x): return f"{x=}"`, b: `def f(x): return f"{x = }"`},
		{name: "py_debug_with_fmt", a: `def f(x): return f"{x = :.2f}"`, b: `def f(x): return f"{x =:.2f}"`},
		{name: "py_literal_fmt_spec", a: `def f(x, w): return f"{x: >{w+1}}"`, b: `def f(x, w): return f"{x:>{w+1}}"`},
		{name: "py_nested_debug_format_expr", a: `def f(x, w): return f"{x:{w=}}"`, b: `def f(x, w): return f"{x:{ w = }}"`},
	}
	for _, tc := range diff {
		t.Run(tc.name, func(t *testing.T) {
			ha := parseOneSymbol(t, r, "python", "a.py", tc.a, "f")
			hb := parseOneSymbol(t, r, "python", "a.py", tc.b, "f")
			if ha == hb {
				t.Errorf("%s: expected distinct hashes, both %s", tc.name, ha)
			}
		})
	}
}

func TestBodyHashPythonIndentationAndStatementBoundaries(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	// Dedenting a statement out of an if block with identical tokens must change hash.
	inIf := "def f(cond, x):\n    if cond:\n        x += 1\n        return x\n    return 0\n"
	outIf := "def f(cond, x):\n    if cond:\n        x += 1\n    return x\n    return 0\n"
	if parseOneSymbol(t, r, "python", "a.py", inIf, "f") == parseOneSymbol(t, r, "python", "a.py", outIf, "f") {
		t.Fatal("dedenting statement out of Python if block did not change BodyHash")
	}

	// Inert 2-space vs 4-space block re-indentation must keep the same hash.
	twoSpace := strings.ReplaceAll(inIf, "    ", "  ")
	if parseOneSymbol(t, r, "python", "a.py", inIf, "f") != parseOneSymbol(t, r, "python", "a.py", twoSpace, "f") {
		t.Fatal("inert 2-space vs 4-space Python re-indentation changed BodyHash")
	}

	// Statement-separating newline in JS (`return\n1` vs `return 1`).
	jsSplit := "function f() {\n  return\n  1\n}"
	jsSingle := "function f() {\n  return 1\n}"
	if parseOneSymbol(t, r, "javascript", "a.js", jsSplit, "f") == parseOneSymbol(t, r, "javascript", "a.js", jsSingle, "f") {
		t.Fatal("JS return\\n1 vs return 1 produced identical BodyHash")
	}
}

func TestBodyHashMultilineLiteralCRLFParity(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	cases := []struct {
		name, lang, path, sym string
		lf, changed           string
	}{
		{
			name:    "python_docstring",
			lang:    "python",
			path:    "a.py",
			sym:     "f",
			lf:      "def f():\n    \"\"\"line one\n    line two\"\"\"\n    return 1\n",
			changed: "def f():\n    \"\"\"line one\n    line TWO\"\"\"\n    return 1\n",
		},
		{
			name:    "typescript_template_interp",
			lang:    "typescript",
			path:    "a.ts",
			sym:     "f",
			lf:      "function f(x: number): string {\n  return `line one\n${x}\nline two`;\n}\n",
			changed: "function f(x: number): string {\n  return `line one\n${x}\nline TWO`;\n}\n",
		},
		{
			name:    "javascript_template",
			lang:    "javascript",
			path:    "a.js",
			sym:     "f",
			lf:      "function f() {\n  return `line one\nline two`;\n}\n",
			changed: "function f() {\n  return `line one\nline TWO`;\n}\n",
		},
		{
			name:    "go_raw_string",
			lang:    "go",
			path:    "a.go",
			sym:     "f",
			lf:      "package p\nfunc f() string {\n\treturn `line one\nline two`\n}\n",
			changed: "package p\nfunc f() string {\n\treturn `line one\nline TWO`\n}\n",
		},
		{
			name:    "csharp_verbatim_and_interp",
			lang:    "csharp",
			path:    "A.cs",
			sym:     "F",
			lf:      "class C {\n  string F(int x) {\n    var a = @\"line one\nline two\";\n    var b = $@\"val {x}\nline two\";\n    return a + b;\n  }\n}\n",
			changed: "class C {\n  string F(int x) {\n    var a = @\"line one\nline TWO\";\n    var b = $@\"val {x}\nline two\";\n    return a + b;\n  }\n}\n",
		},
		{
			name:    "rust_multiline_and_raw",
			lang:    "rust",
			path:    "a.rs",
			sym:     "f",
			lf:      "fn f() -> (&'static str, &'static str) {\n    (\"line one\nline two\", r#\"raw one\nraw two\"#)\n}\n",
			changed: "fn f() -> (&'static str, &'static str) {\n    (\"line one\nline TWO\", r#\"raw one\nraw two\"#)\n}\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			crlf := strings.ReplaceAll(tc.lf, "\n", "\r\n")
			hLF := parseOneSymbol(t, r, tc.lang, tc.path, tc.lf, tc.sym)
			hCRLF := parseOneSymbol(t, r, tc.lang, tc.path, crlf, tc.sym)
			if hLF != hCRLF {
				t.Fatalf("%s: LF=%s != CRLF=%s", tc.name, hLF, hCRLF)
			}
			hChanged := parseOneSymbol(t, r, tc.lang, tc.path, tc.changed, tc.sym)
			if hLF == hChanged {
				t.Fatalf("%s: content change produced identical hash %s", tc.name, hLF)
			}
		})
	}
}

// Exercise each additional grammar with a comment inside the declaration,
// and with a literal where the only edit is one significant space.
func TestBodyHashesForAdditionalLanguages(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, tc := range []struct {
		lang, name, source, comment string
	}{
		{"bash", "show", "show() {\n# comment\nprintf '%s' \"a b\"\n}", "# comment"},
		{"c", "show", "const char *show() { /* comment */ return \"a b\"; }", "/* comment */"},
		{"cpp", "show", "const char *show() { /* comment */ return R\"(a b)\"; }", "/* comment */"},
		{"dart", "show", "String show() { /// comment\n return \"a b\"; }", "/// comment"},
		{"elixir", "show", "defmodule Demo do\n def show() do\n  # comment\n  \"a b\"\n end\nend", "# comment"},
		{"erlang", "show", "show() ->\n % comment\n \"a b\".\n", "% comment"},
		{"fsharp", "show", "module Demo\nlet show () =\n    (* comment *)\n    \"a b\"\n", "(* comment *)"},
		{"graphql", "Show", "query Show {\n # comment\n item(text: \"a b\")\n}", "# comment"},
		{"haskell", "show", "module Demo where\nshow x = {- comment -} \"a b\"\n", "{- comment -}"},
		{"hcl", "show", "output \"show\" {\n # comment\n value = \"a b\"\n}", "# comment"},
		{"java", "show", "class App { String show() { /* comment */ return \"a b\"; } }", "/* comment */"},
		{"julia", "show", "function show()\n #= comment =#\n return \"a b\"\nend", "#= comment =#"},
		{"kotlin", "show", "fun show(): String { /* comment */ return \"a b\" }", "/* comment */"},
		{"lua", "show", "function show()\n -- comment\n return \"a b\"\nend", "-- comment"},
		{"objc", "show", "const char *show() { /* comment */ return \"a b\"; }", "/* comment */"},
		{"ocaml", "show", "let show () = (* comment *) \"a b\"\n", "(* comment *)"},
		{"php", "show", "<?php function show() { /* comment */ return \"a b\"; }", "/* comment */"},
		{"powershell", "show", "function show {\n # comment\n return \"a b\"\n}", "# comment"},
		{"proto", "Show", "message Show {\n // comment\n optional string value = 1 [default = \"a b\"];\n}", "// comment"},
		{"r", "show", "show <- function() {\n # comment\n \"a b\"\n}", "# comment"},
		{"ruby", "show", "def show\n # comment\n \"a b\"\nend", "# comment"},
		{"scala", "show", "object App { def show(): String = { /* comment */ \"a b\" } }", "/* comment */"},
		{"sql", "report", "CREATE VIEW report AS SELECT /* comment */ 'a b' AS label;", "/* comment */"},
		{"svelte", "show", "<script>function show() { /* comment */ return 'a b'; }</script>", "/* comment */"},
		{"swift", "show", "func show() -> String { /* comment */ return \"a b\" }", "/* comment */"},
		{"vue", "show", "<script lang=\"ts\">function show(): string { /* comment */ return 'a b' }</script>", "/* comment */"},
		{"zig", "show", "fn show() []const u8 {\n // comment\n return \"a b\";\n}", "// comment"},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			plain := strings.Replace(tc.source, tc.comment, "", 1)
			literal := strings.Replace(tc.source, "a b", "a  b", 1)
			checkBodyHashPair(t, r, tc.lang, "", tc.name, tc.source, plain, true)
			checkBodyHashPair(t, r, tc.lang, "", tc.name, tc.source, literal, false)
		})
	}
}

// The byte streams were recorded by hashing each symbol separately. Pin
// both ancestors and descendants, including multipart declarations and
// a literal that is longer than the hash writer's buffer.
func TestNestedBodyHashCompatibility(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, tc := range []struct{ lang, path, source, hashes string }{
		{
			"csharp", "c.cs",
			"class Outer { class Inner { int F(){ return 1; } int G(){ return 2; } } void Done() {} }",
			"Outer/7fa7b793da807d1c Inner/acad9d2fd5b7c14d F/d44014d04345391c G/bfe403f2d1f1d82c Done/b646f34a4001903c",
		},
		{
			"python", "run.py",
			"class Runner:\n    @classmethod\n    def outer(cls, x):\n        def inner():\n            return f'{x=}'\n        return inner()\n    def next(self):\n        return 2\n",
			"Runner/dfac49c2488a2752 outer/54416cd21e50c7aa inner/e39f3991b173e707 next/2cb513d49bf16699",
		},
		{
			"typescript", "mod.ts",
			"class Dispatcher { @trace() read() { return 'value' } write(){function nested() { return 1; } return nested() } }",
			"Dispatcher/3146a9bb8bc589bd read/19147a48ae6d79de write/9bcf357a48da1fdb nested/ec661b0f7a8f9027",
		},
		{
			"rust", "mod.rs",
			"pub struct Value {}\nimpl Value { #[inline]\nfn first()->u32 { 3 }\nfn second(&self)->u32 { Self::first() } }",
			"Value/8e38a04b0711acc5 Value/e05eb0726e0f5569 first/2bebe7150440c5ce second/1d7901aacbaca0b9",
		},
		{
			"java", "App.java",
			"class App { String run() { return \"" + strings.Repeat("x", 9000) + "\"; } void stop() {} }",
			"App/ec0ea9d890a82577 run/7a09dee0f95dd5f3 stop/924f0c1d29e1a7ef",
		},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			res, err := r.ParseFile(tc.lang, tc.path, []byte(tc.source))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, s := range res.Symbols {
				got = append(got, s.Name+"/"+s.BodyHash)
			}
			if strings.Join(got, " ") != tc.hashes {
				t.Errorf("body hashes = %v, want %s", got, tc.hashes)
			}
		})
	}
}
