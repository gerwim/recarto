package gomethods

import (
	"context"
	"path"
	"slices"
	"testing"
)

func buildTest(t *testing.T, files map[string]string) *Index {
	t.Helper()
	var b Builder
	for file, text := range files {
		b.Add(path.Join("example.org/shop", path.Dir(file)), file, []byte(text))
	}
	idx, err := b.Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func check(t *testing.T, idx *Index, name string, up bool, want ...string) {
	t.Helper()
	got := idx.Lookup(Root{Name: name}, up)
	var names []string
	for _, m := range got {
		value := m.Name
		if m.Pointer {
			value = "*" + value
		}
		names = append(names, value)
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("%s up=%v: got %q want %q", name, up, names, want)
	}
}

func TestGoMethodSets(t *testing.T) {
	idx := buildTest(t, map[string]string{
		"orders/api.go": `package orders
    import "context"
    type ID string
    type Loader interface { Load(ctx context.Context, key ID, limit ...int) ([]byte, error) }
    type Closer interface { Close() error }
    type Store interface { Loader; Closer }
    type Empty interface {}
    type Integer interface { ~int; Close() error }
    type Hidden interface { read() }
    type local int
    func (local) read() {}
    type Alias = local`,
		"impl/store.go": `package impl
    import api "example.org/shop/orders"
    import ctx "context"
    type Good struct{}
    type Decorator struct { *Good }
    type ByValue struct { Good }
    type Shadow struct { Good; Close string }
    type Wrong struct{}
    type ID string
    type WrongKey struct{}
    type private int
    func (private) read() {}
    func (Wrong) Load(ctx.Context, api.ID, []int) ([]byte, error)
    func (WrongKey) Load(ctx.Context, ID, ...int) ([]byte, error)`,
		"impl/other.go": `package impl
    import "example.org/shop/orders"
    import "context"
    func (*Good) Load(context.Context, orders.ID, ...int) (b []uint8, err error) {panic("must not execute")}
    func (Good) Close() error {return nil}`,
	})
	check(t, idx, "Loader", false, "*Good", "Decorator", "*ByValue", "*Shadow")
	check(t, idx, "Store", false, "*Good", "Decorator", "*ByValue")
	check(t, idx, "Closer", false, "Good", "Decorator", "ByValue")
	check(t, idx, "Good", true, "*Loader", "*Store", "Closer")
	check(t, idx, "Hidden", false, "local")
	check(t, idx, "Integer", false)
	check(t, idx, "Empty", false)
	check(t, idx, "Decorator", true, "Loader", "Store", "Closer")
}

func TestIncompleteGoTypesCannotProveAMatch(t *testing.T) {
	idx := buildTest(t, map[string]string{
		"x.go": `package p
 type One interface{ Do() }
 type Broken interface{ Missing; Do() }
 type UsesMissing interface{ Take(missing) }
 type ExternalType interface{ Take(constant.Missing) }
 type Invalid interface{ Take(another) }
 type KeyError interface{ Read(map[[]int]string) }
 type Run struct{}
 func (Run) Do()
 func (Run) Take(undefined)
 func (Run) Read(map[[]int]string)
 type Generic[T any] interface{ Do() }
 type BrokenImpl[T any] struct{}
 func (BrokenImpl[T]) Do()`,
	})
	check(t, idx, "One", false, "Run")
	check(t, idx, "Run", true, "One")
	for _, name := range []string{"Broken", "UsesMissing", "ExternalType", "Invalid", "Generic", "KeyError"} {
		check(t, idx, name, false)
	}
}

func TestImportsAndPositions(t *testing.T) {
	idx := buildTest(t, map[string]string{
		"jobs/job.go":  "package jobs\nimport \"vendor.example/clock\"\n//line terms.go:444\ntype Job interface{ Schedule(when clock.Tick) }\n",
		"other/job.go": "package other\ntype Job interface{ Execute() }\n",
		"a.go":         "package main\nimport instant \"vendor.example/clock\"\ntype Active struct{}\nfunc (*Active) Schedule(instant.Tick)\n",
		"b.go":         "package main\nimport \"different.example/clock\"\ntype Other int\nfunc (Other) Schedule(clock.Tick)\nfunc (Other) Execute()",
		"broken.go":    "package main\ntype Syntax struct{???",
	})
	check(t, idx, "Job", false, "*Active", "Other")
	check(t, idx, "Other", true, "Job")
	for _, root := range []Root{{Name: "Job", Package: "jobs"}, {Name: "Job", Path: "jobs/job.go", Line: 4}} {
		matches := idx.Lookup(root, false)
		if len(matches) != 1 || matches[0].Name != "Active" || matches[0].Path != "a.go" || matches[0].Line != 3 || !matches[0].Struct || !matches[0].Pointer {
			t.Errorf("%+v => %+v", root, matches)
		}
	}
	if got := idx.Lookup(Root{Name: "Job", Path: "jobs/job.go", Line: 444}, false); len(got) != 0 {
		t.Errorf("used rewritten //line: %+v", got)
	}
	if got := idx.Lookup(Root{Name: "Active"}, true); len(got) != 1 || got[0].Line != 4 || got[0].Path != "jobs/job.go" {
		t.Errorf("wrong location %+v", got)
	}
}

func TestBuildSelectionAndContext(t *testing.T) {
	b := new(Builder)
	b.Add("demo", "a.go", []byte("package demo\ntype Target interface{F()}\ntype Hit struct{}"))
	b.Add("demo", "ignored.go", []byte("//go:build recarto_unsupported\n\npackage demo\nfunc (Hit) F()"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := b.Build(ctx); err != context.Canceled {
		t.Fatal(err)
	}
	idx, err := b.Build(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if got := idx.Lookup(Root{Name: "Target"}, false); len(got) != 0 {
		t.Errorf("inactive build matched %+v", got)
	}
}

func TestIncompleteEmbeddingCannotProvePromotion(t *testing.T) {
	idx := buildTest(t, map[string]string{
		"p.go": `package p
    import "third.party/external"
    type Closer interface{ Close() }
    type Local int
    func (Local) Close()
    type External struct{ Local; external.Unknown }
    type Bad struct { Local; Undefined }
    type Explicit struct{ external.Unknown }
    func (*Explicit) Close()
    type Unknown interface{ Closer; external.Maybe }
    type Partial interface{ Missing; Close() }
    type Second interface{ Partial }
    type Cycle interface{ Cycle; Close() }
    type Tagger interface{ Tag([num]byte) }
    const num=5
    func (Local) Tag([5]byte)`,
	})
	check(t, idx, "Closer", false, "Local", "*Explicit")
	check(t, idx, "Tagger", false, "Local")
	check(t, idx, "Local", true, "Closer", "Tagger")
}

func FuzzGoDeclarations(f *testing.F) {
	f.Add("type Reader interface{Read([]byte)(int,error)};type T struct{};func (T) Read([]byte)(int,error)")
	f.Add("type Reader interface{ A; Bad() };type A interface{Reader}")
	f.Add("type T = struct{ Broken };type Reader interface{Missing}")
	f.Add("import \"pkg/test\"; type Reader interface{ M(test.Value) }")
	f.Fuzz(func(t *testing.T, decls string) {
		if len(decls) > 8192 {
			t.Skip()
		}
		idx := buildTest(t, map[string]string{"a.go": "package p\n" + decls})
		idx.Lookup(Root{Name: "Reader"}, false)
		idx.Lookup(Root{Name: "T"}, true)
	})
}

func TestMethodLookupIgnoresUnrelatedFieldErrors(t *testing.T) {
	idx := buildTest(t, map[string]string{"stream.go": `package store
 type Stream interface { Read() }
 type Data struct{ fields Missing }
 type Handle struct{ *Data }
 func (*Handle) Read()
 type Wrapper struct{ *Handle }
 type Outer struct{ Wrapper; details Incomplete }
 `})
	check(t, idx, "Stream", false, "*Handle", "Wrapper", "Outer")
}
