package parse

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const rustSrc = `use std::fmt::{self, Display};
use crate::geo::Point as P;
mod inner { pub fn helper() {} }
mod decl;
/// docs
#[derive(Debug, Clone)]
pub struct Circle<T> { r: T }
pub union Bits { a: u32 }
pub enum Shape { Round(f64), Empty }
type Alias = Circle<f64>;
pub trait Area: Display { fn area(&self) -> f64; fn twice(&self) -> f64 { self.area() * 2.0 } }
impl<T> Circle<T> { pub fn new(r: T) -> Self { Self::make(r) } fn make(r: T) -> Self { Circle { r } } }
impl fmt::Display for Circle<f64> { fn fmt(&self, f: &mut fmt::Formatter) -> fmt::Result { write!(f, "{}", self.area()) } }
macro_rules! sq { ($x:expr) => { $x * $x }; }
extern "C" { fn abs(x: i32) -> i32; }
#[test]
// a comment between attribute and item
fn run(s: &dyn Area, m: &mut Circle<f64>) {
    let x: Circle<f64> = Circle::new(1.0);
    let y = Circle { r: 2.0 };
    let z = Circle::<f64>::default();
    fn nested() {}
    assert_eq!(compute(foo.bar(1), inner::helper()), y, (1, 2), vec!(1));
    x.area();
    super::up();
}
`

// TestParseRust pins the Rust extraction end to end on one file: every item
// kind exactly once (no function_item double-captured as function and method),
// attribute-widened spans, every edge kind, and the receiver bindings.
func TestParseRust(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("rust", "src/lib.rs", []byte(rustSrc))
	if err != nil {
		t.Fatal(err)
	}

	var syms []string
	for _, s := range res.Symbols {
		syms = append(syms, fmt.Sprintf("%s %s %d-%d@%d", s.Kind, s.Name, s.StartLine, s.EndLine, s.NameLine))
	}
	wantSyms := []string{
		"module inner 3-3@3", "function helper 3-3@3",
		"struct Circle 6-7@7", // span widened over #[derive], not the doc comment
		"struct Bits 8-8@8",
		"enum Shape 9-9@9", "enum_member Round 9-9@9", "enum_member Empty 9-9@9",
		"type Alias 10-10@10",
		"trait Area 11-11@11", "method area 11-11@11", "method twice 11-11@11",
		"impl Circle 12-12@12", "method new 12-12@12", "method make 12-12@12",
		"impl Circle 13-13@13", "method fmt 13-13@13",
		"macro sq 14-14@14",
		"function abs 15-15@15",
		"function run 16-26@18", // #[test] widened across the comment
		"function nested 22-22@22",
	}
	if !slices.Equal(syms, wantSyms) {
		t.Errorf("symbols:\n got %s\nwant %s", strings.Join(syms, ", "), strings.Join(wantSyms, ", "))
	}

	var edges []string
	for _, e := range res.Edges {
		edges = append(edges, fmt.Sprintf("%s %s %s %d", e.Kind, e.DstName, e.Recv, e.Line))
	}
	wantEdges := []string{
		"imports Display  1", "imports Point  2",
		"annotates derive  6", "annotates Debug  6", "annotates Clone  6",
		"extends Display  11", "calls area self 11",
		"calls make Self 12",
		"extends Display  13", "references write  13", "calls area self 13",
		"annotates test  16",
		"calls new Circle 19",
		"calls default Circle 21",
		// inside assert_eq!: compute, foo.bar and inner::helper are calls; `y, (1, 2)`
		// and the nested vec!(1) are not (punctuation separates them)
		"references assert_eq  23", "calls compute  23", "calls bar foo 23", "calls helper inner 23",
		"calls area x 24",
		"calls up  25",
	}
	slices.Sort(edges)
	slices.Sort(wantEdges)
	if !slices.Equal(edges, wantEdges) {
		t.Errorf("edges:\n got %s\nwant %s", strings.Join(edges, ", "), strings.Join(wantEdges, ", "))
	}

	binds := map[string]map[string]bool{}
	for _, b := range res.Bindings {
		if binds[b.Name] == nil {
			binds[b.Name] = map[string]bool{}
		}
		binds[b.Name][b.TypeName] = true
	}
	for name, typ := range map[string]string{
		"s": "Area", "m": "Circle", "x": "Circle", "y": "Circle", "z": "Circle", "f": "Formatter",
	} {
		if !binds[name][typ] {
			t.Errorf("binding %s: want %s, got %v", name, typ, binds[name])
		}
	}
	// self/Self are bound to the impl (or trait) type for each body.
	for _, name := range []string{"self", "Self"} {
		if !binds[name]["Circle"] || !binds[name]["Area"] {
			t.Errorf("binding %s: want Circle and Area, got %v", name, binds[name])
		}
	}
}

// rustParser returns a parse func over one registry (compiling the queries is
// the expensive part) closed when the test ends.
func rustParser(t *testing.T) func(src string) Result {
	t.Helper()
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.Close)
	return func(src string) Result {
		t.Helper()
		res, err := r.ParseFile("rust", "src/lib.rs", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
}

// TestParseRustCallShapes pins one call edge (callee + receiver) for every call
// shape, plain and turbofish, written directly and inside a macro's arguments.
// The plain and turbofish forms are separate patterns in rust.scm and once
// drifted apart (crate::f::<T>() emitted nothing). Inside a macro the receiver
// is the token before `.` or `::`, skipping the receiver's type arguments.
func TestParseRustCallShapes(t *testing.T) {
	parseRust := rustParser(t)
	for _, c := range []struct{ call, recv, macroRecv string }{
		{"f()", "", ""},
		{"f::<u8>()", "", ""},
		{"x.f()", "x", "x"},
		{"x.f::<u8>()", "x", "x"},
		{"self.f()", "self", "self"},
		{"T::f()", "T", "T"},
		{"T::f::<u8>()", "T", "T"},
		{"a::T::f()", "T", "T"},
		{"a::T::f::<u8>()", "T", "T"},
		{"T::<u8>::f()", "T", "T"},
		{"crate::a::T::<Vec<u8>>::f::<i32>()", "T", "T"},
		{"Self::f()", "Self", "Self"},
		{"self::f()", "", ""},
		{"self::f::<u8>()", "", ""},
		{"super::f()", "", ""},
		{"super::f::<u8>()", "", ""},
		{"crate::f()", "", ""},
		{"crate::f::<u8, Vec<Vec<u8>>>()", "", ""},
		{"f::<g::<u8>>()", "", ""}, // g sits in f's turbofish: not a call
		{"<T as Tr>::f()", "T", "T"},
		{"<T as Tr>::f::<u8>()", "T", "T"},
		{"<crate::Box<T> as a::Tr>::f()", "Box", "Box"},
		{"<Box<u8>>::f()", "Box", "Box"},
	} {
		for _, form := range []struct{ src, recv string }{
			{"fn caller() { " + c.call + "; }", c.recv},
			{"fn caller() { check!(1, " + c.call + "); }", c.macroRecv},
		} {
			var calls []string
			for _, e := range parseRust(form.src).Edges {
				if e.Kind == "calls" {
					calls = append(calls, e.DstName+" recv="+e.Recv)
				}
			}
			if want := []string{"f recv=" + form.recv}; !slices.Equal(calls, want) {
				t.Errorf("%s: calls %v, want %v", form.src, calls, want)
			}
		}
	}
}

// TestParseRustMacroNonCalls: inside a macro's token trees only an identifier
// followed directly (or after a turbofish) by a parenthesized tree is a call,
// and the macro invocation itself is a reference, not a call.
func TestParseRustMacroNonCalls(t *testing.T) {
	parseRust := rustParser(t)
	for _, args := range []string{"x, (1, 2)", "vec![1]", "a::b", "f::<u8>", "x.y", "[1, 2] (3)", "f::<u8>::g"} {
		src := "fn caller() { check!(" + args + "); }"
		var calls, refs []string
		for _, e := range parseRust(src).Edges {
			switch e.Kind {
			case "calls":
				calls = append(calls, e.DstName)
			case "references":
				refs = append(refs, e.DstName)
			}
		}
		if len(calls) != 0 || !slices.Equal(refs, []string{"check"}) {
			t.Errorf("%s: calls %v (want none), references %v (want [check])", src, calls, refs)
		}
	}
}

func TestRustDataAndQuotedTokens(t *testing.T) {
	res := rustParser(t)(`
pub const SIZE: usize = 8;
const _: () = ();
pub static START: usize = 0;
trait Buffer { const LIMIT: usize; }
fn gen() {
    let _ = stringify!(fake());
    assert_eq!(stringify!(nested()), "nested()");
    let _ = quote::quote!(fn output() { phantom(); });
    items!(pub fn wrapped() {});
    assert_eq!(service.load::<Vec<u8>>(), vec![1]);
}`)
	var defs, calls []string
	for _, s := range res.Symbols {
		defs = append(defs, s.Kind+" "+s.Name)
	}
	for _, e := range res.Edges {
		if e.Kind == "calls" {
			calls = append(calls, e.Recv+"."+e.DstName)
		}
	}
	if !slices.Equal(defs, []string{"constant SIZE", "static START", "trait Buffer", "constant LIMIT", "function gen"}) {
		t.Errorf("definitions = %v", defs)
	}
	if !slices.Equal(calls, []string{"service.load"}) {
		t.Errorf("calls = %v, want [service.load]", calls)
	}
}

// TestParseRustBindingShapes pins a receiver binding x -> Area for every type
// shape, as a parameter AND as a typed let: the two once had separate type lists
// and drifted (let x: &dyn Area<u32> bound nothing).
func TestParseRustBindingShapes(t *testing.T) {
	parseRust := rustParser(t)
	shapes := []string{
		"Area", "&Area", "&mut Area", "Area<u8>", "&Area<u8>", "a::Area", "&a::Area",
		"a::Area<u8>", "&mut a::Area<u8>", "&dyn Area", "&dyn Area<u8>", "&mut dyn Area<u8>",
		"&dyn a::Area", "&dyn a::Area<u8>",
		"&&a::Area<u16>", "&(dyn Area + Send + Sync)",
	}
	var srcs []string
	for _, ty := range shapes {
		srcs = append(srcs, "fn f(x: "+ty+") {}", "fn f() { let x: "+ty+" = todo!(); }")
	}
	srcs = append(srcs, "fn f(x: impl Area) {}", "fn f(x: impl Area<u8>) {}", "fn f(x: impl a::Area) {}")
	for _, src := range srcs {
		var got []string
		for _, b := range parseRust(src).Bindings {
			got = append(got, b.Name+":"+b.TypeName)
		}
		if !slices.Equal(got, []string{"x:Area"}) {
			t.Errorf("%s: bindings %v, want [x:Area]", src, got)
		}
	}
}

// TestParseRustMacroScanIsLinear guards security finding F1: an unbalanced
// `a::<a::<…` run inside one macro made every identifier rescan the rest of the
// token tree for its turbofish closer — 32 KB took 4m16s to parse. The matching
// is now one stack pass, so even 4x that input parses in well under a second.
func TestParseRustMacroScanIsLinear(t *testing.T) {
	parseRust := rustParser(t)
	for _, c := range []struct {
		src   string
		calls int
	}{
		{"fn f() { m!(" + strings.Repeat("a::<", 32000) + "); }", 0},
		{"fn f() { m!(" + strings.Repeat("a::<", 16000) + strings.Repeat(">", 16000) + "()); }", 1},
		{"fn f() { m!(" + strings.Repeat("a::<u8>(), ", 16000) + "); }", 16000},
	} {
		start := time.Now()
		res := parseRust(c.src)
		elapsed := time.Since(start)
		calls := 0
		for _, e := range res.Edges {
			if e.Kind == "calls" {
				calls++
			}
		}
		if calls != c.calls || elapsed > 10*time.Second {
			t.Errorf("%d-byte macro: %d calls in %v, want %d calls in well under 10s", len(c.src), calls, elapsed, c.calls)
		}
	}
}

func TestRustNestedMacros(t *testing.T) {
	parseRust := rustParser(t)
	res := parseRust(`fn f() {
    check!(outer([inner!(object.read /* gap */ ::<Vec<_>>(deep()))]), end());
}`)
	var got []string
	for _, e := range res.Edges {
		if e.Kind == "calls" {
			got = append(got, e.Recv+"."+e.DstName)
		}
	}
	want := []string{".outer", "object.read", ".deep", ".end"}
	if !slices.Equal(got, want) {
		t.Errorf("nested calls = %v, want %v", got, want)
	}
}

func TestRustScopedTypes(t *testing.T) {
	res := rustParser(t)(`
use crate::core::Engine as E;
trait Loader { type Item; }
impl<T> crate::Loader for &mut crate::core::Engine<T> {
    type Item = T;
    fn run(&self) { let a = Self::new(); }
}
fn read<T: Loader + Send>(x: &T) {}
fn write<T>(y: T) where T: io::Writer {}
fn example() {
    let b = crate::core::Engine::<i32>::new();
    let c = crate::core::Engine::<i32> { value: 1 };
    let d = E::new::<i32>();
    let e: Box<dyn Loader> = Box::new(b);
    let unknown = some_factory();
}
mod other {
    use crate::net::Endpoint as E;
    fn example(z: &E) {}
}
`)
	var bindings []string
	for _, b := range res.Bindings {
		bindings = append(bindings, b.Name+":"+b.TypeName)
	}
	want := []string{"E:Engine", "E:Endpoint", "T:Loader", "T:Send", "T:Writer", "self:Loader", "Self:Loader", "self:Engine", "Self:Engine", "a:Engine", "x:Loader", "x:Send",
		"y:Writer", "b:Engine", "c:Engine", "d:Engine", "e:Box", "z:Endpoint"}
	slices.Sort(bindings)
	slices.Sort(want)
	if !slices.Equal(bindings, want) {
		t.Errorf("bindings = %v, want %v", bindings, want)
	}
	var items []string
	for _, s := range res.Symbols {
		if s.Kind == "impl" || s.Kind == "type" {
			items = append(items, s.Kind+" "+s.Name)
		}
	}
	if !slices.Equal(items, []string{"type Item", "impl Engine", "type Item"}) {
		t.Errorf("impl and associated types = %v", items)
	}
}

// Imports are visible throughout the enclosing block. A submodule does
// not implicitly inherit a parent's imports.
func TestRustUseAliasScopes(t *testing.T) {
	res := rustParser(t)(`
fn run() {
    ping();
    { use second::other as ping; ping(); }
    api::ping();
    x.ping();
}
use first::call as ping;
mod isolated { fn run() { ping(); } }
`)
	var names []string
	for _, e := range res.Edges {
		if e.Kind == "calls" {
			names = append(names, e.Syntax+":"+e.DstName)
		}
	}
	want := []string{":call", ":other", "path:ping", "member:ping", ":ping"}
	if !slices.Equal(names, want) {
		t.Errorf("alias uses = %v, want %v", names, want)
	}
}

func TestRustConstModifiers(t *testing.T) {
	parse := rustParser(t)
	const src = `pub enum Choice<T> { Yes(T), No }
impl<T> Choice<T> {
    /// Is an answer available?
    #[inline]
    pub const fn answered(&self) -> bool { matches!(*self, Choice::Yes(_)) }

    pub const fn check(self, f: impl [const] FnOnce(T) -> bool + [const] Destruct) -> bool { false }

    pub const fn map<U, F>(self, f: F) -> Choice<U>
    where F: [const] FnOnce(T) -> U + [const] Destruct, { Choice::No }
}
pub const trait Lookup {
    type Result;
    fn find(&self) -> Self::Result;
    fn first(&self) -> Self::Result { self.find() }
}
pub struct Directory<A>(A);
const impl<A: [const] Provider + [const] Destruct> Lookup for Directory<A> {
    type Result = usize;
    fn find(&self) -> usize { 3 }
}
`
	symbols := func(code string) map[string]Symbol {
		t.Helper()
		items := make(map[string]Symbol)
		for _, s := range parse(code).Symbols {
			items[s.Kind+" "+s.Name] = s
		}
		return items
	}
	got := symbols(src)
	for _, tc := range []struct {
		key, prefix string
		start, name uint
	}{
		{"method answered", "#[inline]", 4, 5},
		{"method check", "pub const fn check", 7, 7},
		{"method map", "pub const fn map", 9, 9},
		{"trait Lookup", "pub const trait Lookup", 12, 12},
		{"impl Directory", "const impl<A:", 18, 18},
		{"method find", "fn find", 20, 20},
	} {
		s := got[tc.key]
		if s.StartLine != tc.start || s.NameLine != tc.name || !strings.HasPrefix(src[s.StartByte:s.EndByte], tc.prefix) {
			t.Errorf("%s: wrong span %+v", tc.key, s)
		}
	}
	reformatted := symbols(strings.ReplaceAll(src, "[const]", "[\n const\n]"))
	plain := symbols(strings.NewReplacer("[const] ", "", "const impl", "impl", "const trait", "trait").Replace(src))
	for _, key := range []string{"method check", "method map", "trait Lookup", "impl Directory"} {
		if got[key].BodyHash != reformatted[key].BodyHash || got[key].BodyHash == plain[key].BodyHash {
			t.Errorf("%s: const edit must change the hash, formatting must preserve it", key)
		}
	}
	if got["method answered"].BodyHash != plain["method answered"].BodyHash {
		t.Error("unrelated syntax recovery changed a normal const fn")
	}
}

func TestRustFunctionSignatures(t *testing.T) {
	res := rustParser(t)(`#[rustc_intrinsic]
pub const unsafe fn atomic_load<T: Copy>(src: *const T) -> T;
mod inner { pub unsafe fn simd_insert<T, U>(x: T, idx: u32, val: U) -> T; }
extern "C" { fn foreign(); }
trait Loader { fn load(&self); }
`)
	var got []string
	for _, s := range res.Symbols {
		if s.Kind == "function" || s.Kind == "method" {
			got = append(got, fmt.Sprintf("%s %s %d", s.Kind, s.Name, s.NameLine))
		}
	}
	want := []string{"function atomic_load 2", "function simd_insert 3", "function foreign 4", "method load 5"}
	if !slices.Equal(got, want) {
		t.Errorf("signatures got %v, want %v", got, want)
	}
}

func TestRustTraitImplVisibility(t *testing.T) {
	parse := rustParser(t)
	const src = `pub impl(self) const unsafe trait CommandExt {
    fn uid(&mut self, id: u32) -> &mut Self;
    fn gid(&mut self, id: u32) -> &mut Self;
}
`
	var hashes []string
	for _, code := range []string{src, strings.Replace(src, " impl", "", 1), strings.Replace(src, "self", "crate", 1)} {
		s := parse(code).Symbols
		if len(s) != 3 || s[0].Kind != "trait" || s[0].Name != "CommandExt" || s[0].StartByte != 0 ||
			s[1].Name != "uid" || s[1].Kind != "method" || s[2].Name != "gid" || s[2].Kind != "method" {
			t.Fatalf("trait and methods: %+v", s)
		}
		if slices.Contains(hashes, s[0].BodyHash) {
			t.Error("visibility edit did not change trait hash")
		}
		hashes = append(hashes, s[0].BodyHash)
	}
}

func TestRustDeclarativeMacros(t *testing.T) {
	const code = `#[doc = "description"]
pub macro add($x:expr) { call($x) }
macro rows($($v:expr),*) { $(copy($v);)* }
pub(crate) macro choose {
    ($x:expr) => { if check($x) { first() } else { second() } }
}
pub fn invoke() { add!(build()); choose![a]; rows! { b } }
`
	parse := rustParser(t)
	res := parse(code)
	var defs, calls, refs []string
	for _, s := range res.Symbols {
		defs = append(defs, fmt.Sprintf("%s %s %d-%d@%d", s.Kind, s.Name, s.StartLine, s.EndLine, s.NameLine))
	}
	want := []string{"macro add 1-2@2", "macro rows 3-3@3", "macro choose 4-6@4", "function invoke 7-7@7"}
	if !slices.Equal(defs, want) {
		t.Fatalf("got %v, want %v", defs, want)
	}
	for _, edge := range res.Edges {
		switch edge.Kind {
		case "references":
			refs = append(refs, edge.DstName)
		case "calls":
			calls = append(calls, edge.DstName)
		}
	}
	if !slices.Equal(calls, []string{"build"}) || !slices.Equal(refs, []string{"add", "choose", "rows"}) {
		t.Fatalf("got calls %v, references %v", calls, refs)
	}
	for _, change := range []struct{ old, new string }{
		{"call", "changed"},
		{"$x:expr", "$x:tt"},
		{"pub macro", "pub(crate) macro"},
	} {
		edited := parse(strings.Replace(code, change.old, change.new, 1))
		if len(edited.Symbols) != len(want) || res.Symbols[0].BodyHash == edited.Symbols[0].BodyHash {
			t.Errorf("missed edit to %q", change.old)
		}
	}
}

func TestRustStructuralImplNamesAndBindings(t *testing.T) {
	parse := rustParser(t)
	for _, tc := range []struct{ owner, want string }{
		{"u32", "u32"}, {"str", "str"}, {"&'a str", "str"}, {"!", "!"}, {"()", "()"},
		{"*const T", "*const T"}, {"*mut T", "*mut T"},
		{"&'a mut [u8]", "[u8]"}, {"[MaybeUninit<T>; N]", "[MaybeUninit<T>; N]"},
		{"(T,)", "(T,)"}, {"(Bound<T>, Bound<T>)", "(Bound<T>, Bound<T>)"},
		{"(T,\n  bool)", "(T, bool)"}, {"fn(&T) -> u8", "fn(&T) -> u8"},
		{"wrapper!(*const T)", "wrapper!(*const T)"},
		{"(dyn Reader)", "Reader"}, {"&crate::Reader<X>", "Reader"},
	} {
		src := fmt.Sprintf("impl Report for %s { fn report(&self, x: %s) {} }", tc.owner, tc.owner)
		p := parse(src)
		if len(p.Symbols) < 1 || p.Symbols[0].Kind != "impl" || p.Symbols[0].Name != tc.want {
			t.Errorf("%s: expected impl %s, got %+v", tc.owner, tc.want, p.Symbols)
		}
		for _, name := range []string{"self", "Self", "x"} {
			if !slices.ContainsFunc(p.Bindings, func(b TypeBinding) bool { return b.Name == name && b.TypeName == tc.want }) {
				t.Errorf("%s: missing %s binding to %s in %+v", tc.owner, name, tc.want, p.Bindings)
			}
		}
	}
	// Arbitrary expressions in length arguments and macros must never
	// become symbol names or get replicated into all the method names.
	for _, owner := range []string{`[T; { count("data") }]`, `wrapper!("data")`, "[" + strings.Repeat("X", 512) + "]"} {
		p := parse("impl Report for " + owner + " { fn report(&self) {} }")
		if slices.ContainsFunc(p.Symbols, func(s Symbol) bool { return s.Kind == "impl" }) || len(p.Bindings) > 0 {
			t.Errorf("unsafe owner captured: %+v %+v", p.Symbols, p.Bindings)
		}
	}
}

func TestRustNegativeImplKeepsOnlyATraitReference(t *testing.T) {
	res := rustParser(t)(`
impl !Send for ThreadLocal {}
impl<T> ! /* a gap */ crate::Marker<T> for Restricted<T> {}
impl Allowed for ! {}
impl Allowed for wrapper!(T) {}
trait Super: Send {}
`)
	var got []string
	for _, e := range res.Edges {
		if e.Kind == "extends" || e.Syntax == "negative_impl" {
			got = append(got, fmt.Sprintf("%d %s %s %s", e.Line, e.Kind, e.DstName, e.Syntax))
		}
	}
	want := []string{"2 references Send negative_impl", "3 references Marker negative_impl",
		"4 extends Allowed ", "5 extends Allowed ", "6 extends Send "}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestRustInherentImplDispatch(t *testing.T) {
	parse := rustParser(t)
	for _, tc := range []struct{ source, want string }{
		{`impl Queue { fn drain(&mut self) {} }`, "inherent"},
		{`mod jobs { impl<T> Queue<T> where T: Sync { fn next(&self) {} } }`, "inherent"},
		{`impl<T> other::Queue<T> { fn new() {} }`, ""},
		{`impl other::Run for Queue { fn run(&self) {} }`, ""},
		{`impl<T> Read for &Queue<T> {}`, ""},
		{`impl !Send for Queue {}`, ""},
		{`fn scoped() { impl Queue { fn drain(&mut self) {} } }`, ""},
		{`impl dyn Queue { fn drain(&self) {} }`, ""},
	} {
		var got []string
		for _, s := range parse(tc.source).Symbols {
			if s.Kind == "impl" {
				got = append(got, s.Dispatch)
			}
		}
		if len(got) != 1 || got[0] != tc.want {
			t.Errorf("%s: dispatch %q, want %q", tc.source, got, tc.want)
		}
	}
}

func TestRustSelfCallSyntax(t *testing.T) {
	parse := rustParser(t)
	var hashes []string
	for _, tc := range []struct{ body, recv, syntax string }{
		{"self.read()", "self", "member"},
		{"self /* same */ .read( )", "self", "member"},
		{"other.read()", "other", "member"},
		{"Self::read(self)", "Self", "type_hint"},
	} {
		res := parse("impl Frame { fn decode(&self, other: &Frame) -> u8 { " + tc.body + " } }")
		if len(res.Symbols) != 2 || res.Symbols[0].Dispatch != "inherent" || res.Symbols[1].Name != "decode" {
			t.Fatalf("%s: symbols %v", tc.body, res.Symbols)
		}
		hashes = append(hashes, res.Symbols[1].BodyHash)
		var calls []string
		for _, e := range res.Edges {
			if e.Kind == "calls" {
				calls = append(calls, e.Syntax+":"+e.Recv+":"+e.DstName)
			}
		}
		if !slices.Equal(calls, []string{tc.syntax + ":" + tc.recv + ":read"}) {
			t.Errorf("%s: calls %v", tc.body, calls)
		}
	}
	if hashes[0] != hashes[1] || hashes[0] == hashes[2] || hashes[0] == hashes[3] {
		t.Errorf("receiver and syntax changes should affect body hashes, spacing should not: %v", hashes)
	}
}
