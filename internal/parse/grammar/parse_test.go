package grammar

import (
	"strings"
	"testing"

	sitter "github.com/tree-sitter/go-tree-sitter"
)

func TestParseErrorIdentifiesSource(t *testing.T) {
	_, _, err := Parse("unsupported", "src/input.ext", nil)
	if err == nil || !strings.Contains(err.Error(), "src/input.ext") || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("missing source path or grammar in %v", err)
	}
}

func TestAmbiguousHeader(t *testing.T) {
	for _, tc := range []struct{ file, source, want string }{
		{"lib.h", "/* class or template */\nstruct List { struct List *next; };", "c"},
		{"lib.h", "#pragma once\nnamespace lib { template<class T> struct List { T data; }; }", "cpp"},
		{"lib.h", "// @interface example\nnamespace api { class Sink {}; }", "cpp"},
		{"lib.h", "#ifndef SINK_H\n#define SINK_H\nclass Sink {};\n#endif", "cpp"},
		{"lib.h", "extern int namespace; void set(int class);", "c"},
		{"lib.h", "class Sink { public: virtual void write() = 0; };", "cpp"},
		{"lib.h", "#import <Foundation/Foundation.h>\n@interface Sink : NSObject\n- (void)write;\n@end", "objc"},
		{"lib.h", "void incomplete(", "c"},
		{"lib.h", "#define SDK_API\nSDK_API void init();\ntemplate <class T> T clamp(T x) { return x; }", "cpp"},
		{"lib.h", "#define SDK_API\nSDK_API void init();\n// template <class T> T clamp(T x) { return x; }", "c"},
		{"lib.h", "#define SDK_API\nSDK_API void init();\nint template = 0;", "c"},
		{"lib.h", "#define SDK_API\nSDK_API void init();\n#ifdef __cplusplus\ntemplate <class T> T clamp(T x) { return x; }\n#endif", "c"},
		{"lib.h", "#define SDK_API\nSDK_API void init();\n#if defined(__cplusplus)\ntemplate <class T> T clamp(T x) { return x; }\n#endif", "c"},
		{"lib.c", "#define SDK_API\nSDK_API void init();\ntemplate <class T> T clamp(T x) { return x; }", "c"},
		{"lib.c", "class Sink {};", "c"},
	} {
		tree, id, err := Parse("c", tc.file, []byte(tc.source))
		if err != nil {
			t.Fatal(err)
		}
		tree.Close()
		if id != tc.want {
			t.Errorf("%s %q used %s, want %s", tc.file, tc.source, id, tc.want)
		}
	}
}

// Split each UTF-8 width at every possible interior byte, in a literal and
// an identifier. A bad chunk boundary must not truncate the following code.
func TestInputChunkBoundaries(t *testing.T) {
	for _, char := range []string{"é", "漢", "𐐀"} {
		for split := 1; split < len(char); split++ {
			prefix := "package p\nvar "
			start := prefix + strings.Repeat(" ", inputChunkSize-len(prefix)-split) + char + " = \""
			source := start + strings.Repeat("x", 2*inputChunkSize-len(start)-2*split) + char + "\"\nfunc Finish() {}\n"
			tree, _, err := Parse("go", "source.go", []byte(source))
			if err != nil {
				t.Fatal(err)
			}
			root := tree.RootNode()
			if root.HasError() || root.EndByte() != uint(len(source)) || !strings.Contains(root.ToSexp(), "function_declaration") {
				t.Errorf("split %q at %d: %s", char, split, root.ToSexp())
			}
			tree.Close()
		}
	}
}

func TestKotlinCompactCompanion(t *testing.T) {
	const code = `class Box {
    companion object { fun label() = "kept }" }
    fun get() = label()
}
class Reader { fun read() = 0 }
fun next() = Box.label()`
	src := []byte(code)
	tree, id, err := Parse("kotlin", "Box.kt", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	root := tree.RootNode()
	if root.HasError() || id != "kotlin" || string(src) != code {
		t.Fatalf("failed to recover compact companion: %s", root.ToSexp())
	}
	if last := root.NamedChild(2); last == nil || last.StartPosition().Row != 5 || last.Utf8Text(src) != "fun next() = Box.label()" {
		t.Fatalf("lost source positions: %s", root.ToSexp())
	}
}

// Early F# bindings repeatedly requested the same offsets in these
// unfinished declarations. Recovery should now reach the end of the file.
func TestFSharpIncompleteMember(t *testing.T) {
	for _, src := range []string{
		"type=class\nValue member t)i",
		"type T() =\n    member _.Value = 1\n    member t)is.Total() = this.Value\n",
	} {
		tree, _, err := Parse("fsharp", "draft.fs", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		end := tree.RootNode().EndByte()
		tree.Close()
		if end != uint(len(src)) {
			t.Errorf("parser stopped at %d, want all %d bytes", end, len(src))
		}
	}
}

func TestSourceInputStalledRecovery(t *testing.T) {
	in := sourceInput{src: make([]byte, inputChunkSize+1), furthest: -1}
	if got := len(in.read(0, sitter.Point{})); got != inputChunkSize {
		t.Fatalf("initial read: %d bytes", got)
	}
	for i := 4096; i <= 4098; i++ {
		in.read(i, sitter.Point{})
		for range maxRevisitBytes / revisitChunkSize {
			if got := len(in.read(i-1, sitter.Point{})); got != revisitChunkSize {
				t.Fatalf("revisit before limit: %d bytes", got)
			}
		}
	}
	if data := in.read(1, sitter.Point{}); data != nil || !in.stalled {
		t.Fatal("expected to stop a parser repeatedly revisiting old input")
	}
	if in.read(4, sitter.Point{}) != nil {
		t.Fatal("resumed after reporting end of input")
	}
}

func TestParserBytesPreserveOffsets(t *testing.T) {
	const code = "é 漢 𐐀 \xff\xfe\nlet t = '�'\xe2\x82"
	src := []byte(code)
	if got, want := string(parserBytes(src)), "é 漢 𐐀   \nlet t = '�'  "; got != want {
		t.Errorf("sanitized source = %q, want %q", got, want)
	}
	if string(src) != code {
		t.Fatal("parser modified the input")
	}
}

func TestDartIncompleteEncoding(t *testing.T) {
	const tail = "\nvoid finish() {}"
	src := []byte("A\t(" + strings.Repeat("\xa6", 4096) + ")0;" + tail)
	tree, _, err := Parse("dart", "draft.dart", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if tree.RootNode().EndByte() != uint(len(src)) {
		t.Fatal("lost the end of the source after malformed UTF-8")
	}
}

// The Dart lexer can reach EOF while scanning a long malformed token
// and then revisit the line once per operator during error recovery.
func TestDartLongRevisitedLine(t *testing.T) {
	src := []byte("mixin" + strings.Repeat("^", 2382) + " A{A A()")
	tree, _, err := Parse("dart", "draft.dart", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if tree.RootNode().EndByte() != uint(len(src)) {
		t.Fatal("lost the end of the source during error recovery")
	}
}

func TestRustIncompleteExpression(t *testing.T) {
	// Minimized from fuzzing. A malformed expression at the end of a block
	// kept the parser revisiting the closing brace until the read limit.
	const code = `fn main() {
    let a = 0"0(""00( %0( %0("!'A")'00(0)00()%.0()0()}`
	src := []byte(code)
	tree, _, err := Parse("rust", "draft.rs", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	root := tree.RootNode()
	fn := root.NamedChild(0)
	if string(src) != code || fn == nil || fn.Kind() != "function_item" || fn.Utf8Text(src) != code ||
		fn.EndPosition() != endPoint(src) {
		t.Fatalf("recovered tree did not preserve the source: %s (%v)", root.ToSexp(), root.EndPosition())
	}
}

func TestZigIncompleteBlocks(t *testing.T) {
	// With incomplete blocks following an earlier error, the grammar can
	// continue recovering indefinitely after consuming the entire file.
	src := []byte("const C = struct{ fn x() u32 { a > b return 1; }\n fn next() u32 {return twice(self.read()); //")
	tree, _, err := Parse("zig", "draft.zig", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	root := tree.RootNode()
	if root.EndByte() != uint(len(src)) || root.EndPosition().Row != 1 || !strings.Contains(root.ToSexp(), "function_declaration") {
		t.Fatalf("recovered tree did not preserve the source: %s (%v)", root.ToSexp(), root.EndPosition())
	}
}

func TestObjectiveCIncompleteString(t *testing.T) {
	const code = "@protocolA+\"00000000000A00000000000000000000000000000000(0A{00000A 00A "
	src := append([]byte(code), '!') // recovery must leave even spare capacity alone
	tree, _, err := Parse("objc", "draft.m", src[:len(code)])
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	root := tree.RootNode()
	if root.EndByte() != uint(len(code)) || root.EndPosition().Column != uint(len(code)) || string(src) != code+"!" {
		t.Fatalf("recovery changed the source or its length: end %v, source %q", root.EndPosition(), src)
	}
}

// Error recovery can probe the line ending and then return to the last
// token many times. Neither read needs a whole revisit chunk.
func TestSourceInputShortRevisits(t *testing.T) {
	in := sourceInput{src: make([]byte, 12<<10), furthest: -1}
	eof := len(in.src)
	in.read(eof, sitter.Point{})
	for range maxReadRetries / 2 {
		in.read(eof, sitter.Point{})
		if got := len(in.read(eof-1, sitter.Point{})); got != 1 {
			t.Fatalf("short revisit before byte limit: %d bytes", got)
		}
	}
	in.read(eof, sitter.Point{})
	if !in.stalled {
		t.Fatal("unbounded EOF probes")
	}
}

func TestSvelteRevisitedLine(t *testing.T) {
	// Malformed tags on a single line make the lexer alternate between
	// earlier input and EOF, using less than the full buffer near the end.
	// Exercise the read limits independently of the shorter production
	// timeout, which can expire under the race and address sanitizers.
	src := []byte(strings.Repeat("< *", 1800))
	tree, err := parseLimited("svelte", src, nil, 10_000_000)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if tree.RootNode().EndByte() != uint(len(src)) {
		t.Fatal("lost the end of the source during error recovery")
	}
}
