package graph

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func goMethodLinks(t *testing.T, e *Engine, wt string) []string {
	t.Helper()
	var got []string
	err := scan(t.Context(), e.st.DB, `
SELECT f.path||':'||e.dst_recv||'.'||e.dst_name||' -> '||d.path||':'||n.qualified_name
 FROM edge_candidates c
 JOIN edges e ON e.id=c.edge_id
 JOIN files f ON f.id=e.file_id
 JOIN nodes n ON n.id=c.dst_node_id
 JOIN files d ON d.id=n.file_id
 WHERE f.worktree=? AND f.language='go' AND e.kind='calls' AND e.dst_recv<>'' AND c.confidence>=0.8
 ORDER BY 1`, func(rows *sql.Rows) error {
		var s string
		if err := rows.Scan(&s); err != nil {
			return err
		}
		got = append(got, s)
		return nil
	}, wt)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func checkGoReceiverCount(t *testing.T, e *Engine, wt string, want int) {
	t.Helper()
	var got int
	if err := e.st.DB.QueryRow(`SELECT count(*) FROM files f JOIN edges e ON e.file_id=f.id
 WHERE f.worktree=? AND f.language='go' AND e.kind='calls' AND e.dst_recv<>'' AND e.dst_node_id IS NOT NULL`, wt).Scan(&got); err != nil || got != want {
		t.Errorf("selected %d receivers, want %d, error %v", got, want, err)
	}
}

func TestGoMethodsStayInPackage(t *testing.T) {
	wt := t.TempDir()
	const types = "package report\ntype Reader interface { Read() int }\ntype Box[T any] struct{ value T }"
	const method = "package report\nfunc (b *Box[T]) Read() T {return b.value}"
	for file, data := range map[string]string{
		"client/print.go": `package report
import outside "external.example/other"
func show(x Reader, y *Box[int], z outside.Box) int {
	return x.Read() + y.Read() + z.Read()
}`,
		"client/types.go":      types,
		"client/read.go":       method,
		"client/extra_test.go": "package report_test\ntype Reader interface { Read() int }",
		"another/types.go":     types,
		"another/read.go":      method,
		"unrelated.go":         "package other\ntype Box struct{}\nfunc (b Box) Read() int{return 3}",
	} {
		writeBumped(t, wt, file, data)
	}
	e := fromScratch(t, wt)
	check := func(stage string, want ...string) {
		t.Helper()
		checkGoReceiverCount(t, e, wt, len(want))
		if got := goMethodLinks(t, e, wt); !slices.Equal(got, want) {
			t.Errorf("%s: got %v want %v", stage, got, want)
		}
	}
	const x = "client/print.go:x.Read -> client/types.go:Reader.Read"
	const y = "client/print.go:y.Read -> client/read.go:Box.Read"
	check("initial", x, y)
	for _, tc := range []struct {
		file, src string
		want      []string
	}{
		{"client/read.go", "package other\nfunc (b *Box[T]) Read() T {return b.value}", []string{x}},
		{"client/read.go", method, []string{x, y}},
		{"client/read.go", "", []string{x}},
		{"client/read_test.go", method, []string{x}},
		{"client/read.go", method, []string{x, y}},
		{"client/types.go", "package other\ntype Reader interface { Read() int }\ntype Box[T any] struct{ value T }", []string{y}},
		{"client/types.go", types, []string{x, y}},
	} {
		if tc.src == "" {
			if err := os.Remove(filepath.Join(wt, tc.file)); err != nil {
				t.Fatal(err)
			}
		} else {
			writeBumped(t, wt, tc.file, tc.src)
		}
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		check(tc.file, tc.want...)
		if got, fresh := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != fresh {
			t.Fatalf("incremental resolution differs after %s = %s", tc.file, tc.src)
		}
	}
}

func TestGoFactoryResultEdits(t *testing.T) {
	wt := t.TempDir()
	const contract = "package demo\ntype Reader interface{Read() int}\ntype Box struct{}\nfunc (b *Box) Read() int{return 3}"
	const create = "package demo\nfunc Make() Reader{return &Box{}}"
	const replacement = "package demo\nfunc Make() *Box{return &Box{}}"
	writeBumped(t, wt, "main.go", `package demo
func compute() int {
	r := Make()
	return r.Read() + Make().Read()
}`)
	writeBumped(t, wt, "types.go", contract)
	writeBumped(t, wt, "factory.go", create)
	writeBumped(t, wt, "other/box.go", contract)
	e := fromScratch(t, wt)
	check := func(want string) {
		t.Helper()
		var links []string
		if want != "" {
			links = []string{"main.go:Make().Read -> types.go:" + want + ".Read", "main.go:r.Read -> types.go:" + want + ".Read"}
		}
		if got := goMethodLinks(t, e, wt); !slices.Equal(got, links) {
			t.Errorf("got %v, want %v", got, links)
		}
	}
	check("Reader")
	for _, tc := range []struct{ src, want string }{
		{replacement, "Box"},
		{"package demo\nfunc Make() (*Box, error){return nil, nil}", ""},
		{"package demo\nfunc Make() outside.Reader{return nil}", ""},
		{"package other\nfunc Make() Reader{return nil}", ""},
		{create, "Reader"},
	} {
		writeBumped(t, wt, "factory.go", tc.src)
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		check(tc.want)
		if got, fresh := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != fresh {
			t.Fatalf("incremental resolution differs after %s", tc.src)
		}
	}
}

func TestGoMultipleFactoryResults(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "types.go", `package paint
type Pen struct{}
type Ink struct{}
func (p Pen) Get(){}
func (i Ink) Get(){}
`)
	writeBumped(t, wt, "draw.go", `package paint
func draw(){
	first, _, last := supplies()
	first.Get()
	last.Get()
	var _, mid, _ = supplies()
	mid.Get()
}
`)
	var e *Engine
	for _, tc := range []struct {
		results string
		want    []string
	}{
		{"(p Pen, x, y *Ink)", []string{"Pen", "Ink", "Ink"}},
		{"(*Ink, Ink, Pen)", []string{"Ink", "Pen", "Ink"}},
		{"(*Ink, Pen)", nil},
		{"(Ink, []Ink, Pen)", []string{"Ink", "Pen", ""}},
	} {
		writeBumped(t, wt, "supplies.go", "package paint\nfunc supplies() "+tc.results+" { panic(0) }")
		if e == nil {
			e = fromScratch(t, wt)
		} else {
			if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
				t.Fatal(err)
			}
			if got, fresh := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != fresh {
				t.Errorf("different indexes after %s", tc.results)
			}
		}
		var want []string
		for i, typ := range tc.want {
			if typ != "" {
				want = append(want, "draw.go:"+[]string{"first", "last", "mid"}[i]+".Get -> types.go:"+typ+".Get")
			}
		}
		if got := goMethodLinks(t, e, wt); !slices.Equal(got, want) {
			t.Errorf("results %s: got %v, want %v", tc.results, got, want)
		}
	}
}

func TestGoReceiverScopes(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "lib.go", `package p
type Value interface { Fetch() }
type First struct{}
func (f First) Fetch(){}
type Second struct{}
func (s Second) Fetch(){}
func Prepare() Value {return First{}}
`)
	writeBumped(t, wt, "run.go", `package p
func inspect(v Value, fn func(v *Second), x any) {
	v.Fetch()
	test := func(v *First) {v.Fetch()}
	v.Fetch()
	switch v:=v.(type) {
	case *First: v.Fetch()
	case Second: v.Fetch()
	case First, *Second: v.Fetch()
	}
	first,ok := x.(*First)
	if ok { first.Fetch() }
	second:= x.(Second)
	second.Fetch()
	v.Fetch()
	test(nil)
}`)
	e := fromScratch(t, wt)
	want := []string{
		"run.go:first.Fetch -> lib.go:First.Fetch",
		"run.go:second.Fetch -> lib.go:Second.Fetch",
		"run.go:v.Fetch -> lib.go:First.Fetch",
		"run.go:v.Fetch -> lib.go:First.Fetch",
		"run.go:v.Fetch -> lib.go:Second.Fetch",
		"run.go:v.Fetch -> lib.go:Value.Fetch",
		"run.go:v.Fetch -> lib.go:Value.Fetch",
		"run.go:v.Fetch -> lib.go:Value.Fetch",
		"run.go:v.Fetch -> lib.go:Value.Fetch",
	}
	if got := goMethodLinks(t, e, wt); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestGoReceiverShadowing(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "file.go", `package p
type Value struct{}
func (Value) Fetch(){}
func Make() Value {return Value{}}
type Other struct{}
func (Other) Fetch(){}
func run(items []Other, a any, z Value) {
	v:=Make()
	v.Fetch()
	for _,v:=range items { v.Fetch() }
	func(v interface{ Fetch() }) { v.Fetch() }(Other{})
	if z:=items[0]; true { z.Fetch() }
	v.Fetch()
	z.Fetch()
}
`)
	e := fromScratch(t, wt)
	want := []string{
		"file.go:v.Fetch -> file.go:Value.Fetch",
		"file.go:v.Fetch -> file.go:Value.Fetch",
		"file.go:z.Fetch -> file.go:Value.Fetch",
	}
	if got := goMethodLinks(t, e, wt); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	checkGoReceiverCount(t, e, wt, len(want))
}

func TestGoEmbeddedMethodEdits(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "types.go", `package store
type Cache struct{}
func (*Cache) Flush(){}
type Store interface {Flush()}
type Backup struct{}
func (Backup) Flush(){}`)
	writeBumped(t, wt, "run.go", "package store\nfunc send(s Service){s.Flush()}")
	writeBumped(t, wt, "other/types.go", "package store\ntype Cache struct{}\nfunc (Cache) Flush(){}")
	var e *Engine
	for _, tc := range []struct {
		def, want string
	}{
		{"struct { *Cache }", "types.go:Cache.Flush"},
		{"struct { Cache; Backup }", ""},
		{"struct { Cache; Flush func() }", ""},
		{"struct { Backup }", "types.go:Backup.Flush"},
		{"struct { Backup }; func (Service) Flush(){}", "api.go:Service.Flush"},
		{"interface { Store }", "types.go:Store.Flush"},
		{"interface {Store; Flush()}", "api.go:Service.Flush"},
		{"struct { other.Cache }", ""},
		{"struct { ref *Cache }", ""},
		{"struct { *Cache }", "types.go:Cache.Flush"},
	} {
		writeBumped(t, wt, "api.go", "package store\ntype Service "+tc.def)
		if e == nil {
			e = fromScratch(t, wt)
		} else {
			if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
				t.Fatal(err)
			}
			if got, fresh := resolveSignature(t, e, wt), resolveSignature(t, fromScratch(t, wt), wt); got != fresh {
				t.Errorf("%s: different incremental and fresh results", tc.def)
			}
		}
		var want []string
		if tc.want != "" {
			want = []string{"run.go:s.Flush -> " + tc.want}
		}
		if got := goMethodLinks(t, e, wt); !slices.Equal(got, want) {
			t.Errorf("%s: got %v, want %v", tc.def, got, want)
		}
		checkGoReceiverCount(t, e, wt, len(want))
	}
}

func TestGoMethodRefreshPreservesGraph(t *testing.T) {
	wt := t.TempDir()
	writeBumped(t, wt, "types.go", "package records\ntype Entry struct{}\nfunc (Entry) Name() string{return \"\"}\ntype Record struct{ Entry }")
	writeBumped(t, wt, "open.go", "package records\nfunc Open() (Record,error){return Record{},nil}")
	writeBumped(t, wt, "main.go", "package records\nfunc Show(){r,_:=Open();r.Name()}")
	e := fromScratch(t, wt)
	want := resolveSignature(t, e, wt)
	if _, err := e.st.DB.Exec(`
 CREATE TRIGGER keep_source BEFORE UPDATE OF source_rowid ON files BEGIN SELECT RAISE(ABORT,'rewrote source'); END;
 CREATE TRIGGER keep_nodes BEFORE DELETE ON nodes BEGIN SELECT RAISE(ABORT,'removed nodes'); END;
 CREATE TRIGGER keep_edges BEFORE DELETE ON edges BEGIN SELECT RAISE(ABORT,'removed edges'); END;
 `); err != nil {
		t.Fatal(err)
	}
	for _, reason := range []parserRefresh{goMethodRefresh, moduleRefresh} {
		if reason == moduleRefresh {
			// A store from before schema 56 has no package calls either.
			if _, err := e.st.DB.Exec(`DELETE FROM module_paths; DELETE FROM module_exports;
 DELETE FROM module_calls; DELETE FROM module_members;`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := e.st.DB.Exec(`
 DELETE FROM call_results;
 UPDATE edges SET syntax='' WHERE syntax='result';
 UPDATE edges SET dst_node_id=NULL WHERE kind='calls';
 DELETE FROM edge_candidates;
 UPDATE nodes SET dispatch='',result_type='';
 UPDATE files SET reparse=?,go_package='';`, reason); err != nil {
			t.Fatal(err)
		}
		if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		if got := resolveSignature(t, e, wt); got != want {
			t.Errorf("after refresh %d\n%s\nwant\n%s", reason, got, want)
		}
	}
}
