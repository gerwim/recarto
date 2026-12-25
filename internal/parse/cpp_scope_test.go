package parse

import (
	"strings"
	"testing"
)

func TestCppConditionalMethods(t *testing.T) {
	const src = `struct Log {
#ifdef SHORT
 int count() { return 1; }
#elif REPORT
 template<typename T> int report(T value) { return 2; }
#else
 #if WRITE
  int store(int n) { return n; }
 #endif
#endif
};
#if USE_FREE
 int outside() { return 0; }
#endif
`
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("cpp", "log.hpp", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"count": "method", "report": "method", "store": "method", "outside": "function"}
	for _, s := range res.Symbols {
		if k := want[s.Name]; k != "" {
			if s.Kind != k {
				t.Errorf("%s is a %s, want %s", s.Name, s.Kind, k)
			}
			delete(want, s.Name)
		}
	}
	if len(want) != 0 {
		t.Errorf("missing %v", want)
	}
}

func TestCppMarkerBeforeNamespace(t *testing.T) {
	const marker = "#define OPEN_API_2\r\n  OPEN_API_2\r\n/* public */\r\n"
	src := marker + "namespace wire { int encode(int n) { return n; } }\nint after() { return 3; }"
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("cpp", "wire.hpp", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, s := range res.Symbols {
		if s.Name == "namespace" {
			t.Errorf("keyword indexed as %s", s.Kind)
		}
		if s.Kind == "namespace" && s.Name == "wire" {
			found = true
			if s.StartByte != uint(len(marker)) || s.NameLine != 4 || src[s.StartByte:s.EndByte] != strings.Split(src[len(marker):], "\n")[0] {
				t.Error("wrong namespace span")
			}
		}
	}
	if !found {
		t.Fatal("missing namespace")
	}
}

func TestCppArgumentCounts(t *testing.T) {
	const src = `int split(int a, int b=3) { return a+b; }
int none(void /* no parameters */) { return 7; }
int many(int start, ...) { return start; }
template<class... T> int pack(T&&... items) { return sizeof...(items); }
int deferred(ARGUMENTS) { return 3; }
template<class... T> int run(T... items) {
  none(/* comment */);
  split(nested(3,4), [](int a, int b) { return a+b; }(1,2));
  many(1, "...", 2);
  pack(items...);
  return 3;
}`
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	res, err := r.ParseFile("cpp", "args.cpp", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"split": 2, "none": 0, "many": -1, "pack": -1, "deferred": -1}
	for _, s := range res.Symbols {
		expected, ok := want[s.Name]
		if !ok {
			continue
		}
		n := -1
		if s.Parameters != nil {
			n = s.Parameters.Count()
			if s.Parameters.Required != 0 || len(s.Parameters.Items) != 0 {
				t.Errorf("unexpected parameter details for %s", s.Name)
			}
		}
		if n != expected {
			t.Errorf("%s accepts up to %d arguments, want %d", s.Name, n, expected)
		}
		delete(want, s.Name)
	}
	calls := map[string]int{"split": 2, "none": 0, "nested": 2, "many": 3, "pack": -1}
	for _, e := range res.Edges {
		if n, ok := calls[e.DstName]; ok && e.Kind == "calls" {
			if e.ArgCount != n {
				t.Errorf("call to %s has %d arguments, want %d", e.DstName, e.ArgCount, n)
			}
			delete(calls, e.DstName)
		}
	}
	if len(want)+len(calls) != 0 {
		t.Errorf("missing declarations %v or calls %v", want, calls)
	}
}
