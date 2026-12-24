package parse

import (
	"slices"
	"testing"
)

func TestGoPackageCalls(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	read := func(src string) Result {
		t.Helper()
		got, err := r.ParseFile("go", "worker.go", []byte("package pipeline\n"+src))
		if err != nil {
			t.Fatal(err)
		}
		if got.Package != "pipeline" {
			t.Fatalf("package = %q", got.Package)
		}
		return got
	}
	res := read(`
var start, next = load(), fetch()
type Job func()
const a, b = 1, 2
func init() { start() }
func Run() { work(); obj.work(); Run(); process[int](5) }
func work() {}
func assembly()
func (Job) work() {}
`)
	if want := []string{"Job", "Run", "a", "assembly", "b", "next", "start", "work"}; !slices.Equal(res.PackageNames, want) {
		t.Errorf("declarations %v want %v", res.PackageNames, want)
	}
	var names []string
	for _, e := range res.Exports {
		s := res.Symbols[e.Symbol]
		if s.Kind != "function" || s.Name != e.Name {
			t.Fatalf("export %+v -> %+v", e, s)
		}
		names = append(names, e.Name)
	}
	if !slices.Equal(names, []string{"Run", "work"}) {
		t.Errorf("exports %v", names)
	}
	var sites []string
	for _, call := range res.Imported {
		e := res.Edges[call.Edge]
		if e.DstName != call.Name || e.Recv != "" || call.Module != res.Package {
			t.Fatalf("call %+v -> %+v", call, e)
		}
		sites = append(sites, e.DstName)
	}
	if !slices.Equal(sites, []string{"load", "fetch", "start", "work", "Run", "process"}) {
		t.Errorf("sites %v", sites)
	}
	for _, src := range []string{
		`func f(x, work func()) { work() }`,
		`func f() (work func()) { work(); return }`,
		`func (work Job) f(){ work() }`,
		`func (j *Job[work]) f(){ _ = work(0) }`,
		`func f[work int](){ _ = work(0) }`,
		`func f() { var x, work func(); work() }`,
		`func f() { _, work := makeJob(); work() }`,
		`func f() { for _, work := range jobs { work() } }`,
		`func f() { select {case work := <-in: work()} }`,
		`func f() { switch work:=x.(type){case func(): work()} }`,
		`func f() { if work:=start(); ok { work() } }`,
		`func f() { type work int; _=work(0) }`,
		`func f() { _=func(work func()) { work() } }`,
		`func f(){work(`,
	} {
		got := read(src)
		for _, c := range got.Imported {
			if c.Name == "work" {
				t.Errorf("shadowed or uncertain call in %s", src)
			}
		}
	}
	dots := read(`import . "other"
 func f(){ Work(); work() }`)
	if len(dots.Imported) != 1 || dots.Imported[0].Name != "work" {
		t.Fatalf("dot import: %+v", dots.Imported)
	}
	partial := read(`func broken(){ work(); _ = + }
 func ok(){ next() }`)
	if len(partial.Imported) != 1 || partial.Imported[0].Name != "next" || len(partial.Exports) != 1 || partial.Exports[0].Name != "ok" {
		t.Fatalf("damaged body affected other functions: %+v %+v", partial.Imported, partial.Exports)
	}
	scope := read(`func f() {
 if work:=work(); ok { work() }
 { work:=work();work() }
 work()
}`)
	var lines []uint
	for _, c := range scope.Imported {
		lines = append(lines, scope.Edges[c.Edge].Line)
	}
	if !slices.Equal(lines, []uint{3, 4, 5}) {
		t.Errorf("unshadowed calls on %v", lines)
	}
}

func TestGoNewValueKeepsSourceLocations(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	src := `package core
func first(){ x:=new(Worker); x.Start(); _=new("hello"); _=new(decode()) }
func after(){ first() }
`
	got, err := r.ParseFile("go", "worker.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Symbols) != 2 || got.Symbols[1].Name != "after" || got.Symbols[1].StartLine != 3 {
		t.Fatalf("missing declarations: %+v", got.Symbols)
	}
	var calls []string
	for _, e := range got.Edges {
		if src[e.StartByte:int(e.StartByte)+len(e.DstName)] != e.DstName {
			t.Fatalf("offset mismatch for %+v", e)
		}
		calls = append(calls, e.DstName)
	}
	if !slices.Equal(calls, []string{"new", "Start", "new", "new", "decode", "first"}) {
		t.Errorf("calls %v", calls)
	}
	if len(got.Bindings) != 1 || got.Bindings[0].TypeName != "Worker" {
		t.Errorf("bindings %+v", got.Bindings)
	}
}

func TestGoReceiverMetadata(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	src := `package p
type Local struct{}
type Part struct { *Local; Alias, ID int; Fetch func() }
type Public interface {Reader; Name() string}
type Conflict struct { Local; Other }
type Unknown struct { ext.Local }
func Open() (a, b *Local, c ext.Local) { panic(0) }
func Lookup[T any](t T) T { return t }
type Holder[T any] struct{ box T }
func (h *Holder[T]) Get() T {return h.box}
func Read(x *ext.Local) {
	first, _, last := Open()
	first.Fetch()
	last.Fetch()
	x.Fetch()
}
`
	res, err := r.ParseFile("go", "client.go", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	dispatch := map[string]string{"Part": "embed,Local,Alias,ID,Fetch,", "Public": "embed,Reader,", "Unknown": "", "Conflict": ""}
	results := map[string]string{"Open": "Local,Local,", "Lookup": "", "Get": ""}
	for _, s := range res.Symbols {
		if want, ok := dispatch[s.Name]; ok {
			if s.Dispatch != want {
				t.Errorf("%s dispatch %q, want %q", s.Name, s.Dispatch, want)
			}
			delete(dispatch, s.Name)
		}
		if want, ok := results[s.Name]; ok {
			if s.ResultType.Name != want {
				t.Errorf("%s result %q, want %q", s.Name, s.ResultType.Name, want)
			}
			delete(results, s.Name)
		}
	}
	if len(dispatch)+len(results) != 0 {
		t.Errorf("missing symbols: %v, %v", dispatch, results)
	}
	if len(res.Results) != 3 || res.Results[0].Index != 0 || res.Results[2].Index != 2 || res.Results[2].Count != 3 {
		t.Errorf("result uses: %v", res.Results)
	}
	if !slices.ContainsFunc(res.Bindings, func(b TypeBinding) bool { return b.Name == "x" && b.TypeName == "ext.Local" }) {
		t.Errorf("lost qualifier: %v", res.Bindings)
	}
	if slices.ContainsFunc(res.Bindings, func(b TypeBinding) bool { return b.Name == "t" && b.TypeName == "T" }) {
		t.Errorf("named generic parameter became a package type: %v", res.Bindings)
	}
}
