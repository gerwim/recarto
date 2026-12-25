package graph

import "testing"

func TestTaskTypeQuestions(t *testing.T) {
	for _, tc := range []struct{ text, name, direction, relation, kind string }{
		{"Which class implements IJob?", "IJob", "down", "implements", "class"},
		{"Which interface does Worker implement?", "Worker", "up", "implements", "interface"},
		{"Which classes implement IJob?", "IJob", "down", "implements", "class"},
		{"What implements Writer?", "Writer", "down", "implements", ""},
		{"List implementations of io::Reader.", "io.Reader", "down", "implements", ""},
		{"List types extending Base in jobs.ts", "Base", "down", "extends", ""},
		{"Show direct subtypes of `Shape`.", "Shape", "down", "", ""},
		{"What does Parser inherit from?", "Parser", "up", "extends", ""},
		{"What interfaces does Worker implement?", "Worker", "up", "implements", "interface"},
		{"Which traits are implemented by Buffer?", "Buffer", "up", "implements", "trait"},
		{"Which classes inherit from the class Queue?", "Queue", "down", "extends", "class"},
		{"Show the superclass of Document.", "Document", "up", "", ""},
	} {
		h := ParseTask(tc.text)
		if !h.TypeQuestion() || len(h.Names) != 1 || h.Names[0] != tc.name || h.Direction != tc.direction || h.Relation != tc.relation || h.Kind != tc.kind {
			t.Errorf("%s matched %+v", tc.text, h)
		}
	}
	for _, query := range []string{
		"Where is PaymentService implemented?", "What implements the payment pipeline?",
		"How does this implement distributed locking?", "Which types implement that?",
		"Implement subtypes of requests in api.go", "Add implementations of PaymentRequest and BillingRequest.",
		"Which class implements user sign-in?", "What does this extend?", "What extends server.cs?",
		"Parent class lookup in getReport", "Explain the implementation of Reader.",
	} {
		if h := ParseTask(query); h.TypeQuestion() {
			t.Errorf("unexpected hierarchy lookup for %q: %+v", query, h)
		}
	}
}

func TestHierarchySearchFiltersBeforeLimit(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"queue.cs": []byte(`namespace Shipping;
interface IJob {}
class Base {}
class Alpha : IJob {}
record Zebra() : IJob {}
class Worker : Base, IJob {}
`),
		"extra.cs": []byte(`namespace Shipping;
class Omega : Shipping.IJob {}`),
		"queue.ts": []byte(`export interface IJob {}
export class Earlier implements IJob {}
`),
	})
	for _, tc := range []struct{ query, kind, lang, want, relation string }{
		{"Which types implement IJob?", "record", "", "Zebra", "implements"},
		{"Which types implement IJob?", "", "typescript", "Earlier", "implements"},
		{"What does Shipping.Worker extend?", "", "csharp", "Base", "extends"},
		{"What interfaces does Worker implement?", "", "", "IJob", "implements"},
		{"Which classes implement Shipping.IJob in extra.cs?", "", "", "Omega", "implements"},
		{"Which classes extend Base?", "", "", "Worker", "extends"},
	} {
		rows, err := e.Search(t.Context(), wt, tc.query, tc.kind, tc.lang, 1)
		if err != nil || len(rows) != 1 || rows[0].Name != tc.want || rows[0].Relation != tc.relation ||
			rows[0].NameOnly() || rows[0].Ref() == "" || !rows[0].DirectMatch() {
			t.Errorf("%s: got %+v, %v", tc.query, rows, err)
		}
	}
	for _, q := range []string{"What implements MissingJob?", "Which classes extend Zebra?", "Which types extend IJob?"} {
		if rows, err := e.Search(t.Context(), wt, q, "", "", 5); err != nil || len(rows) != 0 {
			t.Errorf("%s: unrelated neighbors: %+v, %v", q, rows, err)
		}
	}
}
