package grammar

import (
	"strings"
	"testing"
)

func TestRecoverTemplateMacro(t *testing.T) {
	const decl = "template<typename T> struct Bag { void run() { if (A<T>::x && !B::done()) { return; } } };\n"
	src := "  _EXPORT_2\r\n// API\r\n" + decl + "BEGIN_PUBLIC\n" + strings.Replace(decl, "Bag", "Box", 1)
	b := []byte(src)
	tree, lang, err := Parse("cpp", "bag.cpp", b)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if lang != "cpp" || tree.RootNode().HasError() || string(b) != src {
		t.Fatalf("recovery failed or modified source: %s", tree.RootNode().ToSexp())
	}
	for _, start := range []int{strings.Index(src, "template"), strings.LastIndex(src, "template")} {
		if !recoveredTemplateAt(tree, uint(start)) {
			t.Errorf("missing declaration at byte %d", start)
		}
	}
}

func TestRecoverTemplateLeavesCGuardIntact(t *testing.T) {
	src := []byte("EXPORT int open(void);\n#ifdef __cplusplus\nBEGIN_EXPORT\n" +
		"template <typename T> class Box { void get() { if (A<T>::x && !B::done()) { return; } } };\n#endif\n")
	tree, lang, err := Parse("c", "mixed.h", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if lang != "c" {
		t.Errorf("guarded C++ template changed the header language to %q", lang)
	}
}
