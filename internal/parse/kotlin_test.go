package parse

import (
	"slices"
	"strings"
	"testing"
)

func TestKotlinImportPathAndCompanions(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const src = "package demo . net\n" +
		"import web . util . Fetch as Send\n" +
		"import web.Reader.Companion.read\n" +
		"import web.utils.*\n" +
		"import com.`when`.`if`\n" +
		"@Target(AnnotationTarget.CLASS)\nannotation class Feature\n" +
		"@Feature\nconst val LIMIT = 7\n" +
		"val timeout = 9\n" +
		"class Client {\n" +
		"    companion object {\n" +
		"        const val API = 1\n" +
		"        fun load() = 0\n" +
		"    }\n" +
		"    fun load(id: Int) = id\n" +
		"}\n" +
		"object Factory {\n" +
		"    val NAME = 3\n" +
		"    fun run() {\n" +
		"        val hidden = 1\n" +
		"    }\n" +
		"}\n" +
		"fun combine() = left join right\n"
	got, err := r.ParseFile("kotlin", "Client.kt", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var decls, imports []string
	for _, s := range got.Symbols {
		decls = append(decls, strings.TrimSpace(s.Kind+" "+s.Name+" "+s.Dispatch))
	}
	for _, e := range got.Edges {
		if e.Kind == "imports" {
			if e.Syntax != "kotlin_import" || !strings.HasPrefix(src[e.StartByte:], e.DstName) {
				t.Errorf("wrong import or position: %+v", e)
			}
			imports = append(imports, e.DstName+" "+e.Recv)
		}
	}
	want := []string{"namespace demo.net", "class Feature", "property LIMIT", "property timeout", "class Client",
		"property API companion", "method load companion", "method load", "class Factory",
		"property NAME object", "method run object", "function combine"}
	if !slices.Equal(decls, want) {
		t.Errorf("got declarations %q, want %q", decls, want)
	}
	want = []string{"Fetch web.util.Fetch", "read web.Reader.Companion.read",
		"utils web.utils.*", "`if` com.`when`.`if`"}
	if !slices.Equal(imports, want) {
		t.Errorf("got imports %q, want %q", imports, want)
	}
}

func TestKotlinPropertyScope(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const src = "val top = Format()\n" +
		"object Service {\n" +
		"  val log: Format = Format()\n" +
		"  val handler = object {\n    fun save() = 0\n  }\n" +
		"  fun read() = log.read()\n" +
		"}\n" +
		"fun run() {\n  val local = Format()\n  top.save()\n}\n"
	got, err := r.ParseFile("kotlin", "Service.kt", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var bindings []string
	for _, b := range got.Bindings {
		bindings = append(bindings, b.Name)
		switch b.Name {
		case "top":
			if b.StartByte != 0 || int(b.ScopeEnd) != len(src) {
				t.Errorf("expected a file binding, got %+v", b)
			}
		case "log":
			if int(b.StartByte) != strings.Index(src, "object Service") || int(b.ScopeEnd) != strings.Index(src, "\nfun run") {
				t.Errorf("expected an object binding, got %+v", b)
			}
		case "local":
			if b.ScopeEnd != 0 || int(b.StartByte) != strings.Index(src, "local") {
				t.Errorf("expected a local binding, got %+v", b)
			}
		}
	}
	if !slices.Equal(bindings, []string{"top", "log", "local"}) {
		t.Errorf("unexpected bindings %v", bindings)
	}
	var methods []string
	for _, s := range got.Symbols {
		if s.Kind == "method" {
			methods = append(methods, s.Name+" "+s.Dispatch)
		}
	}
	if !slices.Equal(methods, []string{"save anonymous", "read object"}) {
		t.Errorf("unexpected methods %v", methods)
	}
}

func FuzzKotlinImports(f *testing.F) {
	for _, src := range []string{
		"package a\nimport b.c.X as Local\n@X\nannotation class N",
		"import test.*\nimport other.Api.Companion.make\n",
		"package α.β\nimport 日本.語 as 名\nobject Table {\n val 名 = 7\n}",
		"import a.`when`.`if`\nclass Test { companion object { const val API = 1 ",
		"import a /*skip*/ . b .\nimport c...",
		"@Target(A)\nconst val SIZE = 1\nfun run() = a join b",
		"object Owner {\n val handler = object {\n fun load() = 1\n }\n val output = Format()",
	} {
		f.Add(src)
	}
	r, err := NewRegistry()
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(r.Close)
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 16<<10 {
			t.Skip()
		}
		res, err := r.ParseFile("kotlin", "User.kt", []byte(src))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range res.Edges {
			if e.Kind == "imports" && (e.Syntax != "kotlin_import" || e.DstName == "" ||
				e.StartByte >= uint(len(src)) || !strings.HasPrefix(src[e.StartByte:], e.DstName)) {
				t.Fatalf("invalid import %+v", e)
			}
		}
	})
}
