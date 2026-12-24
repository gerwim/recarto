package parse

import (
	"strings"
	"testing"
)

const cacheTemplate = `template <typename T> class Cache {
    void check() {
        if (trait<T>::ready && !guard::ok()) { return; }
    }
};
`

func TestMacroBeforeTemplateClass(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, path := range []string{"cache.hpp", "cache.h"} {
		t.Run(path, func(t *testing.T) {
			lang, _ := LangForExt(path)
			src := "#define LIB_BEGIN\n  LIB_BEGIN\n/** Cache entries. */\n" + cacheTemplate
			res, err := r.ParseFile(lang, path, []byte(src))
			if err != nil || res.Language != "cpp" {
				t.Fatalf("header parsed as %s, error %v", res.Language, err)
			}
			var class, method bool
			for _, s := range res.Symbols {
				switch s.Name {
				case "Cache":
					class = s.Kind == "class" && s.NameLine == 4 && strings.HasPrefix(src[s.StartByte:], "template")
				case "check":
					method = s.Kind == "method" && s.NameLine == 5 && strings.HasPrefix(src[s.NameByte:], "check()")
				default:
					t.Errorf("unexpected definition %q", s.QualifiedName)
				}
			}
			if !class || !method {
				t.Fatalf("expected Cache and Cache.check with original coordinates, got %v", res.Symbols)
			}
			hash := func(text string) string { return parseOneSymbol(t, r, lang, path, text, "check") }
			original := hash(src)
			if hash(strings.Replace(src, "return;", "/* done */ return;", 1)) != original ||
				hash(strings.Replace(src, "ready", "waiting", 1)) == original {
				t.Fatal("method hash should ignore comments and change with code")
			}
		})
	}
}

func TestBrokenCppScopeNeverNamesMethodAfterClassBody(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	src := "other\n" + cacheTemplate + "void api::Entry<int>::close() {}\n"
	res, err := r.ParseFile("cpp", "broken.hpp", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var valid bool
	for _, s := range res.Symbols {
		if strings.Contains(s.RecvType, "{") || s.Name == "ok" {
			t.Errorf("spurious method from a damaged scope %q.%s", s.RecvType, s.Name)
		}
		valid = valid || s.RecvType == "api.Entry" && s.Name == "close"
	}
	if !valid {
		t.Fatal("lost valid out-of-line method")
	}
}

func TestCppSpecializationsRequireBodies(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	for _, kind := range []string{"class", "struct", "union"} {
		t.Run(kind, func(t *testing.T) {
			src := "template <class T> " + kind + " Storage;\n" +
				"template <> " + kind + " Storage<long>;\n" +
				"template <class T> " + kind + " Storage<T*> { bool empty() { return false; } };\n" +
				"template <> " + kind + " Storage<int> { int size() { return 1; } };\n" +
				kind + " Storage<float> {};\n" // Missing template <> during an edit.
			res, err := r.ParseFile("cpp", "storage.hpp", []byte(src))
			if err != nil {
				t.Fatal(err)
			}
			var owners []uint
			for _, s := range res.Symbols {
				if s.Kind == kind && s.Name == "Storage" && strings.HasPrefix(src[s.NameByte:], "Storage<") {
					owners = append(owners, s.NameLine)
				}
			}
			if len(owners) != 2 || owners[0] != 3 || owners[1] != 4 {
				t.Errorf("expected both %s specializations with bodies at lines 3 and 4, got %v", kind, owners)
			}
		})
	}
}
