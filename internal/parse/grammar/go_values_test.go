package grammar

import (
	"bytes"
	"testing"
)

func TestNewValueSyntax(t *testing.T) {
	src := []byte(`package core
//line fake.go:123
// new("comment")
func run(x int) {
 _ = "new(1)"
 _ = new /* syntax */ ("ok")
 _ = new(x+1)
 _ = new(call(x))
 _ = new(&Config{})
 _ = new([]int{1})
 _ = new([]int)
 _ = new(*Config)
 _ = new(Config)
 _ = new(pkg.Name)
}
func after() {}
`)
	masked := goValueCalls(src)
	if len(masked) != len(src) || bytes.Count(masked, []byte("get")) != 5 || !bytes.Equal(bytes.ReplaceAll(masked, []byte("get"), []byte("new")), src) {
		t.Fatalf("unexpected replacement %q", masked)
	}
	tree, _, err := Parse("go", "worker.go", src)
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if tree.RootNode().HasError() {
		t.Fatal(tree.RootNode().ToSexp())
	}
	if !NeedsGoValueRefresh(src) {
		t.Error("missed upgrade of a damaged file")
	}
	for _, code := range []string{
		`func ok(){ _=new(User) }`,
		`func ok(){ _=new([]bool) }`,
		`func ok(){ _=newItem("x") }`,
		`func broken(){ _=new("yes" }`,
		`func broken(){ _=new("yes"); _ = + }`,
		`// new(10)`,
	} {
		if NeedsGoValueRefresh([]byte("package core\n" + code + "\n")) {
			t.Errorf("unnecessary refresh for %s", code)
		}
	}
}
