package parse

import (
	"slices"
	"testing"

	"github.com/gerwim/recarto/internal/parse/grammar"
)

func TestCallableBodyFollowsOnlyTheDeclaredFunction(t *testing.T) {
	for _, tc := range []struct{ code, body string }{
		{`export const total = function(x) { return x }`, `{ return x }`},
		{`export const total = x => x * 2`, `x * 2`},
		{`export const total = wrap(x => { return x })`, ""},
		{`export const x = () => 1, y = () => 2`, ""},
		{`export function total(x: string): string;`, ""},
		{`export function total(x: string) { return x`, ""},
	} {
		t.Run(tc.code, func(t *testing.T) {
			src := []byte(tc.code)
			tree := grammar.ParseFragment("typescript", src)
			if tree == nil {
				t.Fatal("missing tree")
			}
			defer tree.Close()
			n := tree.RootNode().NamedChild(0)
			var got string
			if b := CallableBody(n); b != nil {
				got = b.Utf8Text(src)
			}
			if got != tc.body {
				t.Errorf("got %q, want %q", got, tc.body)
			}
		})
	}
}

func TestIndexedBodyForms(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, tc := range []struct {
		lang, path, code string
		want             []BodyForm
	}{
		{"typescript", "price.ts", `export function total(x:string): string;
export function total(x:number): number;
export function total(x:any) { return x }`, []BodyForm{BodyUnknown, BodyUnknown, BodySimple}},
		{"typescript", "price.ts", `const calc = { total: (x: number) => sum(x) }`, []BodyForm{BodySimple}},
		{"typescript", "price.ts", `class Cart { total = (x: number) => {const y=x; return y} }`, []BodyForm{BodyCompound}},
		{"javascript", "price.js", `cart.total = function(x) { return x }`, []BodyForm{BodySimple}},
		{"javascript", "price.js", `const total = function*(x) { yield x; yield x*2 }`, []BodyForm{BodyCompound}},
		{"kotlin", "price.kt", `interface Cart {
 fun total(x: Int): Int
}
fun total(x: Int): Int {
 val y = x + 1
 return y
}`, []BodyForm{BodyUnknown, BodyCompound}},
		{"go", "price.go", "package cart\nfunc total(x int)int { /* no calls */ return x*2 }", []BodyForm{BodySimple}},
		{"python", "documented.py", "def total(x):\n    \"Cost.\"\n    return x * 2\n", []BodyForm{BodySimple}},
		{"python", "price.py", "@logged\ndef total(x):\n    y = x * 2\n    return y\n", []BodyForm{BodyCompound}},
		{"rust", "price.rs", `fn total(x: i32) -> i32 { x * 2 }`, []BodyForm{BodySimple}},
		{"java", "Cart.java", `interface Cart { int total(int x); }
class Basket { int total(int x) { return x; } }`, []BodyForm{BodyUnknown, BodySimple}},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			f, err := r.ParseFile(tc.lang, tc.path, []byte(tc.code))
			if err != nil {
				t.Fatal(err)
			}
			var got []BodyForm
			for _, s := range f.Symbols {
				if s.Name == "total" {
					got = append(got, s.BodyForm)
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestCallableBodyAtHonorsDeclarationBoundaries(t *testing.T) {
	for _, tc := range []struct {
		lang, src, want string
	}{
		{"rust", "#[inline]\nfn sum() -> i32 { 4 }", "{ 4 }"},
		{"dart", "int sum() { return 4; }", "{ return 4; }"},
		{"dart", "int first(); int sum() { return 4; }", ""},
		{"go", "func first() {}\nfunc second() {}", ""},
		{"typescript", "export const work = schedule(() => { return 4 })", ""},
		{"erlang", "sum([]) -> 0; sum([A|T]) -> A + sum(T).", ""},
	} {
		t.Run(tc.lang, func(t *testing.T) {
			src := []byte(tc.src)
			tree := grammar.ParseFragment(tc.lang, src)
			if tree == nil {
				t.Fatal("missing tree")
			}
			defer tree.Close()
			var text string
			if b := CallableBodyAt(tree.RootNode(), 0, uint(len(src))); b != nil {
				text = b.Utf8Text(src)
			}
			if text != tc.want {
				t.Errorf("got %q, want %q", text, tc.want)
			}
		})
	}
}

func TestStatementListPreservesMethodWideHandlers(t *testing.T) {
	for _, handler := range []string{"rescue", "ensure"} {
		src := []byte("def run\n start\n work\n" + handler + "\n finish\nend")
		tree := grammar.ParseFragment("ruby", src)
		if tree == nil {
			t.Fatal("missing tree")
		}
		defer tree.Close()
		body := CallableBodyAt(tree.RootNode(), 0, uint(len(src)))
		if body == nil || StatementList(body) != nil {
			t.Errorf("expected full method with %s", handler)
		}
	}
}

func TestStatementFlowRecognizesMultiwayBranches(t *testing.T) {
	for _, tc := range []struct{ lang, code, kind string }{
		{"go", "func f(x int){ switch x { case 1: use(x) } }", "expression_switch_statement"},
		{"go", "func f(x any){ switch x.(type) { case int: use(x) } }", "type_switch_statement"},
		{"go", "func f(){ select { default: use() } }", "select_statement"},
		{"kotlin", "fun f(x: Int) { when(x) {1 -> use(x)} }", "when_expression"},
		{"rust", "fn f(x:i32){ match x { 1 => use_x(x), _ => () } }", "match_expression"},
		{"ruby", "def f(x)\n case x\n when 1 then use(x)\n end\nend", "case"},
		{"python", "def f(x):\n    match x:\n        case 1:\n            use(x)\n", "match_statement"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			tree := grammar.ParseFragment(tc.lang, []byte(tc.code))
			if tree == nil {
				t.Fatal("missing tree")
			}
			defer tree.Close()
			root := tree.RootNode()
			stmts := StatementList(CallableBody(root.NamedChild(0)))
			if stmts == nil || stmts.NamedChildCount() == 0 {
				t.Fatalf("missing statements: %v", root.ToSexp())
			}
			n := StatementNode(stmts.NamedChild(0))
			if n == nil || n.Kind() != tc.kind {
				t.Fatalf("missing branch: %v", root.ToSexp())
			}
			if control, exit := StatementFlow(n); !control || exit {
				t.Errorf("want control, got control=%v, exit=%v", control, exit)
			}
		})
	}
}

func TestCallableBodyUnwrapsTemplatesAndReturnMacros(t *testing.T) {
	for _, tc := range []struct {
		name, lang, code string
	}{
		{"cpp_template", "cpp", "template <typename T>\nT clamp_val(T x) { if (x < 0) { return 0; } return x; }"},
		{"cpp_macro", "cpp", "CLI11_INLINE std::string escape_bin(const std::string &s) { for (char c : s) { if (c == 'x') return s; } return s; }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := []byte(tc.code)
			tree := grammar.ParseFragment(tc.lang, src)
			if tree == nil {
				t.Fatal("missing tree")
			}
			defer tree.Close()
			b := CallableBodyAt(tree.RootNode(), 0, uint(len(src)))
			if b == nil || StatementList(b) == nil {
				t.Fatalf("missing callable statement list for %s: %v", tc.name, tree.RootNode().ToSexp())
			}
		})
	}
}

func TestNestedBlocksDecomposeOversizedControls(t *testing.T) {
	pad := "/*" + string(make([]byte, 520)) + "*/"
	for i := range len(pad) - 4 {
		if pad[i+2] == 0 {
			pad = pad[:i+2] + "x" + pad[i+3:]
		}
	}
	pyPad := "#" + pad[2:len(pad)-2]
	for _, tc := range []struct {
		name, lang, code string
	}{
		{"go_loop", "go", "func f(items []int) int {\n for _, x := range items {\n  " + pad + "\n  if x > 9 { return x }\n }\n return 0\n}"},
		{"python_elif", "python", "def f(rv):\n    if rv is None:\n        " + pyPad + "\n        return 0\n    elif isinstance(rv, dict):\n        return 1\n"},
		{"csharp_switch", "csharp", "class W { bool Check(int mode) {\n switch (mode) {\n  case 1:\n   " + pad + "\n   return true;\n  case 2:\n   return false;\n }\n return true;\n} }"},
		{"php_switch", "php", "<?php function tok($s) {\n switch ($s) {\n  case 1:\n   " + pad + "\n   return 'a';\n  case 2:\n   return 'b';\n }\n}"},
		{"rust_match", "rust", "fn f(x: i32) -> i32 {\n match x {\n  1 => {\n   " + pad + "\n   10\n  }\n  _ => 20,\n }\n}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := []byte(tc.code)
			tree := grammar.ParseFragment(tc.lang, src)
			if tree == nil {
				t.Fatal("missing tree")
			}
			defer tree.Close()
			fn := tree.RootNode().NamedChild(0)
			if tc.lang == "csharp" {
				fn = CallableBody(fn.ChildByFieldName("body").NamedChild(0))
			} else if tc.lang == "php" {
				fn = CallableBody(tree.RootNode().NamedChild(1))
			} else {
				fn = CallableBody(fn)
			}
			list := StatementList(fn)
			if list == nil || list.NamedChildCount() == 0 {
				t.Fatalf("missing top-level list: %s", tree.RootNode().ToSexp())
			}
			found := false
			for i := uint(0); i < list.NamedChildCount(); i++ {
				if n := StatementNode(list.NamedChild(i)); n != nil {
					if b := NestedBlocks(n); len(b) > 0 {
						found = true
						break
					}
				}
			}
			if !found {
				t.Fatalf("expected nested blocks for %s: %s", tc.name, tree.RootNode().ToSexp())
			}
		})
	}
}
