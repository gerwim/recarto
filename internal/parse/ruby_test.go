package parse

import (
	"slices"
	"testing"
)

func TestRubyConstantPaths(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const src = `class Queue < Jobs::Base
  def run
    Jobs::Worker.new(1)
    ::Jobs::Worker.new
    ::Worker.new
    Worker.new
  end
end
class Error < ::RuntimeError
end
`
	result, err := r.ParseFile("ruby", "queue.rb", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ref := range result.Edges {
		path := ref.DstName
		if ref.Recv != "" {
			path = ref.Recv + "." + path
		}
		if ref.Rooted {
			path = "::" + path
		}
		got = append(got, ref.Kind+" "+path)
	}
	want := []string{"extends Jobs.Base", "calls Jobs.Worker", "calls ::Jobs.Worker", "calls ::Worker", "calls Worker", "extends ::RuntimeError"}
	if !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
