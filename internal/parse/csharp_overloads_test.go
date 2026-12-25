package parse

import (
	"slices"
	"testing"
)

func TestCSharpArgumentTypes(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const source = `class Calls {
   void Run(int? i, string? text, byte[] raw, object box, int @event) {
      Forward(i, text, raw!, (int)box, @event);
      Unwrap(i.Value, i.GetValueOrDefault(), i.GetValueOrDefault(8), default(int), new int());
      UnknownValue(box.Value, box.GetValueOrDefault(), i?.GetValueOrDefault(), "txt"u8);
      Literals(true, false, 'x', "test", @"text", 0.1M, 1.5F, 2.0);
      Integers(0x7_F, 2_147_483_648, 3U, 077, 99L, 1UL, 4294967296u, 0xFFFF_FFFF_FFFF_FFFF);
      Mixed(Next(), (bool)box, null, default);
      Named(value: 3);
      ByRef(ref @event);
      Generic<int>(3);
      Lambda(i => Shadow(i));
      void Nested(string i) => Local(i);
      { long count = 4; LocalNumber(count); }
      { var count = Unknown(); Uncertain(count); }
      foreach (byte value in raw) Each(value);
      string[,]? matrix = null;
      Array(matrix);
      UnknownOutside(count, value);
      object Unknown() => new();
      Unsupported(Unknown(), new(), null);
      After(1, /* literal */ false);
   }
}`
	res, err := r.ParseFile("csharp", "Calls.cs", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"Forward":     {"int?", "string", "byte[]", "int", "int"},
		"Unwrap":      {"int", "int", "int", "int", "int"},
		"Literals":    {"bool", "bool", "char", "string", "string", "decimal", "float", "double"},
		"Integers":    {"int", "uint", "uint", "int", "long", "ulong", "ulong", "ulong"},
		"Mixed":       {"", "bool", "", ""},
		"Local":       {"string"},
		"LocalNumber": {"long"},
		"Each":        {"byte"},
		"Array":       {"string[,]"},
		"After":       {"int", "bool"},
	}
	for i, edge := range res.Edges {
		if edge.DstName == "GetValueOrDefault" && edge.ArgCount == 1 {
			if got := res.ArgumentTypes[i]; !slices.Equal(got, []string{"int"}) {
				t.Errorf("nested call has types %q", got)
			}
			continue
		}
		if got := res.ArgumentTypes[i]; !slices.Equal(got, want[edge.DstName]) {
			t.Errorf("%s: types %q, want %q", edge.DstName, got, want[edge.DstName])
		}
		delete(want, edge.DstName)
	}
	if len(want) > 0 {
		t.Errorf("missing calls %v", want)
	}
}
