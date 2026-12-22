package grammar

import (
	"bytes"
	"strings"
	"testing"
)

func TestRustRecoveryPreservesCodeAndOffsets(t *testing.T) {
	const stable = `// const impl Z {}
/* Test [const] bounds and const move || */
const DESC: &str = r#"[const] const trait Q { const impl Z {} }"#;
const STILL: &str = "const move |a| [const]";
macro_rules! example { () => { const impl<T: [const] Trait> X for T {} } }
example!(const trait X {});
#[doc = "const impl [const]"]
pub const fn run() -> u8 { 1 }
`
	const modifiers = `pub const unsafe trait Provider {}
const unsafe impl Provider for u8 {}
fn check() {
    let plus = const move |x| x + 1;
    let also = const || 2;
    let _ = plus(also());
}
fn multi<F>() where F: [
    const
] Fn() + [const] Destruct {}
`
	src := []byte(stable + modifiers)
	base, err := parse("rust", src, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer base.Close()
	masked := maskRustModifiers(base.RootNode(), src)
	want := stable + strings.NewReplacer("[", " ", "]", " ", "const", "/*c*/").Replace(modifiers)
	if string(masked) != want {
		t.Fatalf("unexpected replacement:\n%s\nwant:\n%s", masked, want)
	}
	tree, _, err := Parse("rust", "lib.rs", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	root := tree.RootNode()
	if root.HasError() || root.EndByte() != uint(len(src)) || root.EndPosition().Row != uint(bytes.Count(src, []byte{'\n'})) {
		t.Fatalf("unexpected parse: %s", root.ToSexp())
	}
	if string(src) != stable+modifiers {
		t.Error("recovery modified the source")
	}
}

func TestRustRecoveryKeepsUnrelatedErrors(t *testing.T) {
	src := []byte("const impl<T: [const] Test> A for T { fn f() {} }\nfn unfinished() {")
	tree, _, err := Parse("rust", "lib.rs", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if !tree.RootNode().HasError() || syntaxDamage(tree) == 0 || !strings.Contains(tree.RootNode().ToSexp(), "impl_item") {
		t.Fatalf("expected an intact impl and a remaining error: %s", tree.RootNode().ToSexp())
	}
}

func TestRustMacroRecoveryOnlyChangesDeclarations(t *testing.T) {
	const stable = `// pub macro from_comment {}
const TEXT: &str = r#"macro in_a_string() {}"#;
macro_rules! draft { () => { pub macro generated() {} } }
quote!(macro quoted() {});
`
	const declaration = `pub(crate)
macro collect($($a:ident),*) {
    $(f($a);)*
}
`
	src := []byte(stable + declaration)
	tree, err := parse("rust", src, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	masked := maskRustMacros(tree.RootNode(), src)
	if len(masked) != len(src) || !bytes.HasPrefix(masked, []byte(stable)) || string(src) != stable+declaration {
		t.Fatalf("unexpected mask:\n%s", masked)
	}
	for i, b := range src {
		if b == '\n' && masked[i] != b {
			t.Errorf("lost newline at byte %d", i)
		}
	}
	for _, matcher := range []string{"(", "()) {}", "(')') {}", `(")") {}`, "(/* ) */) {}", "() -> x"} {
		if pos := rustMacroBody([]byte(matcher), 0); pos >= 0 {
			t.Errorf("guessed a brace at %d in ambiguous matcher %q", pos, matcher)
		}
	}
}
