package parse

import (
	"slices"
	"strings"
	"testing"
)

func TestCSharpTargetTypedCreation(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const header = `using Row = global::Store.Item;
class App {
`
	for _, tc := range []struct {
		name, body, want string
	}{
		{"return", "Row Read() { if (ready) return (new()); return new(1); }", "Store.Item Store.Item"},
		{"nullable expression", "Row? Read() => new();", "Store.Item"},
		{"property", "Row First => new(); Row Last { get { return new(); } }", "Store.Item Store.Item"},
		{"indexer", "Row this[int n] { get => new(n); }", "Store.Item"},
		{"local", "Task Outer() { Row Read() => new(); return Done; }", "Store.Item"},
		{"async", "async System.Threading.Tasks.Task<Row> Get() { await Next(); return new(); }", "Store.Item"},
		{"non async", "Task<Row> Get() => new(() => Read());", "Task"},
		{"conditional", "Row Pick() => ready ? new() : new(2);", "Store.Item Store.Item"},
		{"arms", "Row Select(int n) => n switch { 0 => new(), _ => new(5) };", "Store.Item Store.Item"},
		{"yield", "IEnumerable<Row> Each() {yield return new(1); }", "Store.Item"},
		{"list", "System.Collections.Generic.List<Row> All => [new(), new(), ..Others()];", "Store.Item Store.Item"},
		{"array", "Row[] All => [new(),new()]; void Read(){ Row[] rows = {new()}; }", "Store.Item Store.Item Store.Item"},
		{"array creation", "Row[] Create() { return new Row[] { new(), new() }; }", "Store.Item Store.Item"},
		{"nested", "IReadOnlyList<Row[]> Rows() => [[new()], [new()]];", "Store.Item Store.Item"},
		{"initializer", "List<Row> All() => new() { new(4), new(5) };", "List Store.Item Store.Item"},
		{"explicit list", "void Read(){ var x = new List<Row>{new()}; }", "Store.Item"},
		{"dictionary entry", `Dictionary<string,Row> Load() => new() { ["x"] = new(), {"key", new()} };`, "Dictionary Store.Item Store.Item"},
		{"wrong owner", "Row Load() { return Read(new()); }", ""},
		{"nested lambda", "Row Load() { Register(() => { return new(); }); return new(); }", "Store.Item"},
		{"iterator function", "IEnumerable<Row> All() => Take(new());", ""},
		{"var", "void Read(){ var v = new(); }", ""},
		{"map arguments", "void Read(){ var x = new Dictionary<Row,Other>{ {new(),new()} }; }", "Store.Item Other"},
		{"custom collection", "Multi<Row> All() => new() { new() };", "Multi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code := header + tc.body + "\n}"
			res, err := r.ParseFile("csharp", "creation.cs", []byte(code))
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, edge := range res.Edges {
				if edge.Kind != "calls" || edge.Syntax != "new" || !strings.HasPrefix(code[edge.StartByte:], "new(") {
					continue
				}
				if edge.Line != 3 {
					t.Errorf("anchored on line %d, want the new expression on line 3", edge.Line)
				}
				name := edge.DstName
				if edge.Recv != "" {
					name = edge.Recv + "." + name
				}
				if name == "Store.Item" && !edge.Rooted {
					t.Error("lost root on aliased element")
				}
				names = append(names, name)
			}
			if !slices.Equal(names, strings.Fields(tc.want)) {
				t.Errorf("targets %q, want %q", names, tc.want)
			}
		})
	}
}

func TestCSharpArgumentContext(t *testing.T) {
	r, err := NewRegistry()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	const code = `using Item=global::Example.Row;
class Factory {
    void Save(Item @first, System.Collections.Generic.List<Item[]> entries) { }
    void Read() { Save(entries: [[new(2)]], /* comment */ first: new()); }
}`
	res, err := r.ParseFile("csharp", "arguments.cs", []byte(code))
	if err != nil {
		t.Fatal(err)
	}
	var items []Parameter
	for _, s := range res.Symbols {
		if s.Name == "Save" && s.Parameters != nil {
			items = s.Parameters.Items
		}
	}
	row := TypeName{Name: "Example.Row", Rooted: true}
	if len(items) != 2 || items[0].Name != "first" || !slices.Equal(items[0].Types, []TypeName{row}) ||
		!slices.Equal(items[1].Types, []TypeName{{Name: "System.Collections.Generic.List"}, {}, row}) {
		t.Fatalf("parameters %+v", items)
	}
	if len(res.Arguments) != 2 {
		t.Fatalf("argument uses %+v", res.Arguments)
	}
	for i, use := range res.Arguments {
		if use.ParentEnd != uint(strings.LastIndex(code, ");")+1) || use.Name != []string{"entries", "first"}[i] ||
			use.Position != i || use.Elements != 2-2*i || use.Creation.ArgCount != 1-i || !strings.HasPrefix(code[use.Creation.StartByte:], "new(") {
			t.Errorf("argument %d: %+v", i, use)
		}
	}
}
