package parse

import (
	"bytes"
	"testing"
)

// Hooks can run in the middle of any edit. Recovery can omit declarations,
// but every location we return must still identify the original bytes.
func FuzzCSharpLocations(f *testing.F) {
	for _, src := range []string{
		"namespace N; partial class Box<T> { void X() => service\n .Run<T>(new()); }",
		"record Event(int Id); class X { Event Build() => new(9); }",
		"class Handler { void Run() { Api.Send([new(),new()]); } }",
		"using X = global::Api.Value; class Base : A.B<X> { void M(X? x){ x!.Items?.Clear(); } }",
		"class Client { void Run(IServiceProvider p) { var x = p.GetService<T>()!; x.Send(@type: new()); } }",
		"class A { void Run() { var x = new Dictionary<string, int>{",
		"#if DEBUG\r\n[Código]\r\nrecord Résumé(string X);\r\n#endif",
		"extern alias V;\nvar t=new V::Thing();\n",
		"class X { void Run( { obj?.Value!.Call(; }",
		"class X { void Call(int? n) { int[,] a = null; Write(n, a, (byte)3, 10UL); } }",
		"class C { void Run() { var x = await Read().ConfigureAwait(false); x.Build().Save(); } }",
		"record X(in",
	} {
		f.Add([]byte(src))
	}
	r, err := NewRegistry()
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(r.Close)
	f.Fuzz(func(t *testing.T, src []byte) {
		if len(src) > 16<<10 {
			t.Skip()
		}
		res, err := r.ParseFile("csharp", "sample.cs", src)
		if err != nil {
			t.Fatal(err)
		}
		point := func(at, line uint) {
			t.Helper()
			if at > uint(len(src)) || line != uint(1+bytes.Count(src[:at], []byte{'\n'})) {
				t.Fatalf("offset %d and line %d disagree", at, line)
			}
		}
		checkCSharpDeclarations(t, res, point)
		for i, args := range res.ArgumentTypes {
			if i < 0 || i >= len(res.Edges) || res.Edges[i].Kind != "calls" || len(args) != res.Edges[i].ArgCount {
				t.Fatalf("misaligned argument evidence for edge %d: %q", i, args)
			}
		}
		for _, b := range res.Bindings {
			if b.StartByte > uint(len(src)) || b.ScopeEnd > uint(len(src)) || b.ScopeEnd > 0 && b.ScopeEnd <= b.StartByte {
				t.Fatalf("invalid binding %+v", b)
			}
		}
		for _, e := range res.Edges {
			point(e.StartByte, e.Line)
			if e.Kind == "calls" && (e.CallEnd < e.StartByte || e.CallEnd > uint(len(src))) {
				t.Fatalf("invalid call %+v", e)
			}
		}
		checkCSharpDependencies(t, res, uint(len(src)), point)
	})
}

func checkCSharpDeclarations(t *testing.T, res Result, point func(uint, uint)) {
	t.Helper()
	for _, s := range res.Symbols {
		point(s.StartByte, s.StartLine)
		point(s.EndByte, s.EndLine)
		point(s.NameByte, s.NameLine)
		if s.StartByte > s.NameByte || s.NameByte >= s.EndByte || s.Name == "" {
			t.Fatalf("invalid declaration %+v", s)
		}
		if s.LocalEnd > 0 && (s.LocalStart > s.StartByte || s.EndByte > s.LocalEnd) {
			t.Fatalf("invalid local declaration %+v", s)
		}
		if p := s.Parameters; p != nil && (p.Required < 0 || p.Required > len(p.Items)) {
			t.Fatalf("invalid parameters %+v", p)
		}
	}
}

func checkCSharpDependencies(t *testing.T, res Result, size uint, point func(uint, uint)) {
	t.Helper()
	for _, r := range res.Results {
		if r.Name == "" || r.ProducerEnd > r.StartByte || r.StartByte >= r.ScopeEnd || r.ScopeEnd > size {
			t.Fatalf("invalid result use %+v", r)
		}
	}
	for _, arg := range res.Arguments {
		point(arg.Creation.StartByte, arg.Creation.Line)
		if arg.Creation.CallEnd >= arg.ParentEnd || arg.ParentEnd > size || arg.Position < 0 || arg.Elements < 0 || arg.Elements > maxElementDepth {
			t.Fatalf("invalid argument %+v", arg)
		}
	}
}
