package parse

import (
	"slices"
	"strings"
	"testing"
)

func TestJavaArguments(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	src := []byte(`package example;
class Reader {
 Reader(int id) {}
 void mix(Reader this, /* skip */ int first, @Deprecated final java.util.List<Integer>... rest) {}
 void start() {
    mix(/* a */ 1, java.util.List.of(1, 2), java.util.List.of());
    use((key, value) -> key, new int[] {1, 2});
    new Reader(1);
    new Pair<>(/* none */);
 }
}
class Pair<T> {}
record Item(int index, String... names) { Item { } }`)
	res, err := r.ParseFile("java", "Reader.java", src)
	if err != nil {
		t.Fatal(err)
	}
	type form struct {
		required, count int
		variadic        bool
	}
	want := map[string]form{"constructor Reader": {1, 1, false}, "method mix": {1, 2, true}, "method start": {}, "class Pair": {}, "record Item": {1, 2, true}, "constructor Item": {1, 2, true}}
	for _, s := range res.Symbols {
		if s.Name == "Reader" && s.Kind == "class" && s.Dispatch != "explicit_ctor" {
			t.Errorf("Reader has an explicit constructor, got %q", s.Dispatch)
		}
		k := s.Kind + " " + s.Name
		if expected, ok := want[k]; ok {
			if p := s.Parameters; p == nil || (form{p.Required, len(p.Items), p.Variadic}) != expected {
				t.Errorf("%s parameters %+v, want %+v", k, p, expected)
			}
			delete(want, k)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing declarations: %v", want)
	}
	var counts []int
	for _, e := range res.Edges {
		if e.Kind == "calls" {
			counts = append(counts, e.ArgCount)
		}
	}
	slices.Sort(counts)
	if !slices.Equal(counts, []int{0, 0, 1, 2, 2, 3}) {
		t.Errorf("argument counts %v", counts)
	}
}

func TestJavaIncompleteLists(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	res, err := r.ParseFile("java", "Partial.java", []byte(`class Partial { void write(int a, ) {} void run(){ write(1, ); } }`))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range res.Symbols {
		if s.Name == "write" && s.Parameters != nil {
			t.Errorf("partial method parameters %+v", s.Parameters)
		}
	}
	for _, e := range res.Edges {
		if e.Kind == "calls" && e.DstName == "write" {
			if e.ArgCount != -1 {
				t.Errorf("partial call arg count %d", e.ArgCount)
			}
			return
		}
	}
	t.Fatal("missing call to write")
}

func TestJavaArgumentTypes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	src := []byte(`class Demo {
   void run(int num, String[] tags, float grid[][], Object... rest) {
     literals(34, 3.5, 1_000L, -0.5f, (byte)num, true, 'x', "abc", null, 0xFF, 0b110L);
     arrays(new int[2][4], grid, tags, rest, new Item<String>(), new Other[]{});
     { String value="a"; first(value); }
     { short value=2; second(value); }
     for (String item : tags) loop(item);
     other(unknown, num + 1, num, /* comment */ factory());
     new Object() { void run(){ nested(num); } };
   }
 }`)
	res, err := r.ParseFile("java", "Demo.java", src)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string][]string{
		"literals": {"int", "double", "long", "float", "byte", "boolean", "char", "String", "", "int", "long"},
		"arrays":   {"int[][]", "float[][]", "String[]", "Object[]", "Item", "Other[]"},
		"first":    {"String"}, "second": {"short"}, "loop": {"String"}, "other": {"", "", "int", ""},
	}
	for i, edge := range res.Edges {
		types := res.ArgumentTypes[i]
		if want := expected[edge.DstName]; !slices.Equal(types, want) {
			t.Errorf("types for %s: %q, want %q", edge.DstName, types, want)
		}
		delete(expected, edge.DstName)
	}
	if len(expected) != 0 {
		t.Errorf("absent call sites: %v", expected)
	}
}

func TestJavaArrayArgumentTypes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	deep := strings.Repeat("(", 50) + "xs[0]" + strings.Repeat(")", 50)
	src := []byte(`class Demo {
   void run(int[] xs, String[][] tags, Box obj, String text, short... more) {
     byte bytes[] = new byte[2];
     elements((xs[0]), tags[0], tags[1][0], bytes[0], more[0]);
     sizes(tags[0].length, xs.length, new int[5].length, (tags).length);
     unknown(obj.length, missing[0], text.length(), text.length, xs[0].length, xs[1], ` + deep + `);
     { double vals[] = new double[1]; inside(vals[0]); }
     outside(vals[0], xs.length);
     new Object() { void run(){ nested(xs[0], xs.length, 1); } };
   }
 }`)
	res, err := r.ParseFile("java", "Demo.java", src)
	if err != nil {
		t.Fatal(err)
	}
	expected := map[string][]string{
		"elements": {"int", "String[]", "String", "byte", "short"},
		"sizes":    {"int", "int", "int", "int"},
		"unknown":  {"", "", "", "", "", "int", ""},
		"inside":   {"double"}, "outside": {"", "int"}, "nested": {"", "", "int"},
	}
	for i, edge := range res.Edges {
		if want, ok := expected[edge.DstName]; ok {
			if got := res.ArgumentTypes[i]; !slices.Equal(got, want) {
				t.Errorf("types for %s: %q, want %q", edge.DstName, got, want)
			}
			delete(expected, edge.DstName)
		}
	}
	if len(expected) != 0 {
		t.Errorf("absent call sites: %v", expected)
	}
}
