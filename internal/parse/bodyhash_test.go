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

func TestBodyHashFormattingInertVsLogicAcrossLanguages(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	cases := []struct {
		lang      string
		path      string
		sym       string
		base      string
		formatted string
		edited    string
	}{
		{
			lang: "go", path: "a.go", sym: "Add",
			base:      "package p\nfunc Add(a int, b int) int {\n\treturn a + b\n}\n",
			formatted: "package p\r\n// leading\r\nfunc Add(a  int ,  b int )  int {\r\n\t// comment\r\n\r\n\treturn a+b   \r\n}\r\n",
			edited:    "package p\nfunc Add(a int, b int) int {\n\treturn a - b\n}\n",
		},
		{
			lang: "csharp", path: "A.cs", sym: "Add",
			base:      "class C { int Add(int a, int b) { return a + b; } }",
			formatted: "class C {\r\n  /// <summary>doc</summary>\r\n  int Add( int a , int b )\r\n  {\r\n    /* c */ return a+b ;  \r\n  }\r\n}",
			edited:    "class C { int Add(int a, int b) { return a * b; } }",
		},
		{
			lang: "typescript", path: "a.ts", sym: "add",
			base:      "function add(a: number, b: number): number { return a + b; }",
			formatted: "// c\r\nfunction add( a : number , b : number ) : number {\r\n\r\n  return a+b ; // trailing\r\n}",
			edited:    "function add(a: number, b: number): number { return a - b; }",
		},
		{
			lang: "tsx", path: "a.tsx", sym: "Card",
			base:      "function Card(n: string) { return <div>{n}</div>; }",
			formatted: "function Card( n : string ) {\r\n  // c\r\n  return <div>{ n }</div> ;\r\n}",
			edited:    "function Card(n: string) { return <span>{n}</span>; }",
		},
		{
			lang: "javascript", path: "a.js", sym: "add",
			base:      "function add(a, b) { return a + b; }",
			formatted: "/* block */\r\nfunction add( a , b ) {\r\n  return a+b ;  \r\n}",
			edited:    "function add(a, b) { return a * b; }",
		},
		{
			lang: "rust", path: "a.rs", sym: "add",
			base:      "#[inline]\nfn add(a: i32, b: i32) -> i32 { a + b }",
			formatted: "#[inline]\r\n// doc\r\nfn add( a : i32 , b : i32 ) -> i32 {\r\n  /* c */ a+b\r\n}",
			edited:    "#[inline]\nfn add(a: i32, b: i32) -> i32 { a - b }",
		},
		{
			lang: "python", path: "a.py", sym: "add",
			base:      "def add(a, b):\n    return a + b\n",
			formatted: "def add( a , b ):\r\n  # comment\r\n\r\n  return a+b  \r\n",
			edited:    "def add(a, b):\n    return a - b\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.lang, func(t *testing.T) {
			hBase := parseOneSymbol(t, r, tc.lang, tc.path, tc.base, tc.sym)
			hFmt := parseOneSymbol(t, r, tc.lang, tc.path, tc.formatted, tc.sym)
			hEdit := parseOneSymbol(t, r, tc.lang, tc.path, tc.edited, tc.sym)
			if hBase != hFmt {
				t.Errorf("%s formatting-only edit changed hash: %s vs %s", tc.lang, hBase, hFmt)
			}
			if hBase == hEdit {
				t.Errorf("%s logic edit did not change hash: %s", tc.lang, hBase)
			}
		})
	}
}

func TestBodyHashPreservesLiteralsAndCommentText(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	cases := []struct {
		name string
		lang string
		path string
		sym  string
		a    string
		b    string
	}{
		{
			name: "go_string_space", lang: "go", path: "a.go", sym: "F",
			a: `package p; func F() string { return "a b" }`,
			b: `package p; func F() string { return "a  b" }`,
		},
		{
			name: "go_raw_string_indent", lang: "go", path: "a.go", sym: "F",
			a: "package p; func F() string { return `\n  x\n` }",
			b: "package p; func F() string { return `\n    x\n` }",
		},
		{
			name: "go_comment_in_string", lang: "go", path: "a.go", sym: "F",
			a: `package p; func F() string { return "// not a comment" }`,
			b: `package p; func F() string { return "// different" }`,
		},
		{
			name: "ts_template_literal_space", lang: "typescript", path: "a.ts", sym: "f",
			a: "function f(x: string) { return `a ${x} b`; }",
			b: "function f(x: string) { return `a  ${x} b`; }",
		},
		{
			name: "csharp_verbatim_string", lang: "csharp", path: "A.cs", sym: "F",
			a: "class C { string F() => @\"a\n  b\"; }",
			b: "class C { string F() => @\"a\n    b\"; }",
		},
		{
			name: "rust_raw_string", lang: "rust", path: "a.rs", sym: "f",
			a: `fn f() -> &'static str { r#"a b"# }`,
			b: `fn f() -> &'static str { r#"a  b"# }`,
		},
		{
			name: "python_comment_in_string", lang: "python", path: "a.py", sym: "f",
			a: "def f():\n    return '# not a comment'\n",
			b: "def f():\n    return '# other'\n",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ha := parseOneSymbol(t, r, tc.lang, tc.path, tc.a, tc.sym)
			hb := parseOneSymbol(t, r, tc.lang, tc.path, tc.b, tc.sym)
			if ha == hb {
				t.Errorf("%s: expected distinct hashes for %q vs %q, both %s", tc.name, tc.a, tc.b, ha)
			}
		})
	}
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
