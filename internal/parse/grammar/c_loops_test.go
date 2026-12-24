package grammar

import (
	"strings"
	"testing"
)

func TestRecoverLoopMacro(t *testing.T) {
	for _, lang := range []string{"c", "cpp"} {
		for _, loop := range []string{
			"do { run(); } until_ready(p, q);",
			"if (p) { do { if (p) break; run(); } WAIT_NEXT(p, q); }",
			"do /* start */ { run(); } /* end */ NEXT(q);",
			"do { run(); }\n// continue\nNEXT(q);",
			"do { run(); } while (p); do { run(); } NEXT(q);",
		} {
			t.Run(lang+"/"+loop, func(t *testing.T) {
				const next = "int step() { return 2; }"
				text := "int drive() { " + loop + " return 1; }\n" + next
				src := []byte(text)
				if !NeedsLoopRefresh(lang, src) {
					t.Fatal("upgrade would skip the file")
				}
				tree, _, err := Parse(lang, "source."+lang, src)
				if err != nil {
					t.Fatal(err)
				}
				defer tree.Close()
				root := tree.RootNode()
				if root.HasError() || root.NamedChildCount() != 2 ||
					root.NamedChild(0).Kind() != "function_definition" ||
					root.NamedChild(1).Kind() != "function_definition" {
					t.Fatalf("recovered tree: %s", root.ToSexp())
				}
				if string(src) != text || int(root.NamedChild(1).StartByte()) != strings.Index(text, next) {
					t.Fatal("recovery changed source coordinates")
				}
			})
		}
	}
}

func TestLoopRefreshRequiresDamagedLoopAndInvocation(t *testing.T) {
	for _, lang := range []string{"c", "cpp"} {
		for _, stmt := range []string{
			"do { run(); } while (ready()); next();",
			"do { run(); } return 1;",
			"/* do { run(); } NEXT(x); */",
			`const char *s = "do { run(); } NEXT(x);";`,
		} {
			src := []byte("int f() { " + stmt + " }\nint broken = ;")
			if NeedsLoopRefresh(lang, src) {
				t.Errorf("unexpected refresh for %s %s", lang, stmt)
			}
		}
	}
}
