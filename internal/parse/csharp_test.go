package parse

import (
	"slices"
	"testing"
)

func TestCSharpImportsAndScopedAliases(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	source := `global using System;
using static System.Console;
using Alias = Outer.Box;
namespace Left {
    using Alias = global::Inner.Box<int>;
    class C : Alias {
        void Work(Alias value) {
            var next = new Alias();
            Alias.Check();
        }
    }
}
namespace Right {
    class D : Alias {
        void Run(Alias value) { Alias.Check(); }
    }
}`
	res, err := r.ParseFile("csharp", "aliases.cs", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	var edges, bindings []string
	for _, e := range res.Edges {
		target := e.DstName
		if e.Recv != "" {
			target = e.Recv + "." + target
		}
		edges = append(edges, e.Kind+" "+target)
	}
	for _, b := range res.Bindings {
		bindings = append(bindings, b.Name+" "+b.TypeName)
	}
	want := []string{"imports System", "imports System.Console", "imports Outer.Box", "imports Inner.Box",
		"extends Inner.Box", "calls Inner.Box", "calls Inner.Box.Check", "extends Outer.Box", "calls Outer.Box.Check"}
	if !slices.Equal(edges, want) {
		t.Errorf("edges %v, want %v", edges, want)
	}
	want = []string{"value Inner.Box", "next Inner.Box", "value Outer.Box"}
	if !slices.Equal(bindings, want) {
		t.Errorf("bindings %v, want %v", bindings, want)
	}
}
