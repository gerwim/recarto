package graph

import (
	"strings"
	"testing"
)

func TestGraphQLReferencesStayInTheirNamespace(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"api/schema.graphql": []byte(`
interface Item { id: ID! }
type Report implements Item { id: ID!, label: Label }
enum Label { ID, Item }
type Query { Label: Label, report: Report }
directive @Label on FIELD
`),
		"api/show.graphql": []byte(`
fragment Label on Report { label }
query Show { report { ...Label id @Label } }
`),
		"other/schema.graphql": []byte("type Report { id: ID! }\n"),
		"client.go":            []byte("package client\ntype ID string\n"),
	})
	rows, err := e.st.DB.Query(`SELECT e.syntax, e.dst_name, coalesce(t.kind,''), coalesce(f.path,'')
      FROM edges e JOIN files s ON s.id=e.file_id
      LEFT JOIN nodes t ON t.id=e.dst_node_id LEFT JOIN files f ON f.id=t.file_id
      WHERE s.worktree=? AND s.language='graphql' AND e.kind IN ('references','implements')`, wt)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	want := map[string]string{
		"type:ID":         "",
		"interface:Item":  "interface",
		"type:Label":      "enum",
		"type:Report":     "type",
		"directive:Label": "directive",
		"fragment:Label":  "fragment",
	}
	found := map[string]bool{}
	for rows.Next() {
		var syntax, name, kind, path string
		if err := rows.Scan(&syntax, &name, &kind, &path); err != nil {
			t.Fatal(err)
		}
		key := syntax + ":" + name
		if expected, ok := want[key]; !ok || kind != expected || kind != "" && !strings.HasPrefix(path, "api/") {
			t.Errorf("%s resolved to %q in %q, want %q", key, kind, path, expected)
		}
		found[key] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for k := range want {
		if !found[k] {
			t.Errorf("missing reference %s", k)
		}
	}
}

func TestGraphQLAmbiguityAfterIncrementalIndex(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"schema.graphql":    []byte("type Query { shipment: Shipment }"),
		"one/types.graphql": []byte("type Shipment { carrier: String }"),
	})
	ctx := t.Context()
	check := func(expected string) {
		t.Helper()
		var path string
		err := e.st.DB.QueryRow(`SELECT coalesce(f.path,'') FROM edges e
            LEFT JOIN nodes n ON n.id=e.dst_node_id LEFT JOIN files f ON f.id=n.file_id
            WHERE e.kind='references' AND e.dst_name='Shipment'`).Scan(&path)
		if err != nil || path != expected {
			t.Fatalf("resolved Shipment to %q, want %q (%v)", path, expected, err)
		}
		if resolveSignature(t, e, wt) != resolveSignature(t, fromScratch(t, wt), wt) {
			t.Fatal("incremental resolution differs from fresh index")
		}
	}
	check("one/types.graphql")
	for _, step := range []struct{ path, want string }{
		{"two/types.graphql", ""},
		{"types.graphql", "types.graphql"},
		{"duplicate.graphql", ""},
	} {
		writeBumped(t, wt, step.path, "type Shipment { price: Int }")
		if err := e.Reconcile(ctx, wt, FSSource{Root: wt}); err != nil {
			t.Fatal(err)
		}
		check(step.want)
	}
}

func TestParserUpgradeRebuildsEdgesWithoutFabricatingEdits(t *testing.T) {
	e, wt := indexedWorktree(t, map[string][]byte{
		"api.graphql": []byte("type Query { orders: [Order!]! }\ntype Order { id: ID }"),
		"service.ts":  []byte("export function dispatch(){ send() }"),
	})
	_, err := e.st.DB.Exec(`UPDATE files SET reparse=1;
        UPDATE edges SET syntax='', dst_node_id=NULL WHERE kind='references';
        UPDATE nodes SET body_hash='legacy' WHERE name='Order';`)
	if err != nil {
		t.Fatal(err)
	}
	writeBumped(t, wt, "service.ts", "export function dispatch(){ retry() }")
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	if resolveSignature(t, e, wt) != resolveSignature(t, fromScratch(t, wt), wt) {
		t.Fatal("parser upgrade did not refresh the graph")
	}
	for query, want := range map[string]int{
		"SELECT count(*) FROM files WHERE reparse=1":                 0,
		"SELECT count(*) FROM graph_deltas WHERE path='api.graphql'": 0,
		"SELECT count(*) FROM graph_deltas WHERE path='service.ts'":  1,
	} {
		var got int
		if err := e.st.DB.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Errorf("%s: got %d want %d (%v)", query, got, want, err)
		}
	}
}
