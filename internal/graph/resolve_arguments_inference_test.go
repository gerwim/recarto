package graph

import (
	"slices"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

func argumentTargets(t *testing.T, e *Engine, wt string, want ...string) {
	t.Helper()
	rows, err := e.st.DB.Query(`SELECT coalesce(n.qualified_name,'')
FROM call_arguments arg JOIN edges child ON child.id=arg.edge_id
 JOIN files f ON f.id=child.file_id LEFT JOIN nodes n ON n.id=child.dst_node_id
WHERE f.worktree=? ORDER BY f.path,child.start_byte`, wt)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, rows)
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("inferred targets %q, want %q", got, want)
	}
}

func TestCSharpCreationThroughArguments(t *testing.T) {
	const use = `class Client {
    void Run(Service svc, dynamic unknown) {
        svc.Send(second: new(), first: new(1));
        Service.Collect([[new(2)], [new(3)]]);
        var x = new Request(new(), [new(4)]);
        Request next = new(new(), [new(5)]);
        void Local(Data.Flag flag) {}
        Local(new());
        unknown.External(new());
        Service.Overloaded(new());
    }
}`
	const defs = `using Row = global::Data.Item;
record Request(Data.Flag flag, Row[] items);
class Service {
    public void Send(Row first, Data.Flag second) { }
    public static void Collect(List<Row[]> items) { }
    public void External(Data.Flag value) {}
    public static void Overloaded(Row item) { }
    public static void Overloaded(Data.Flag item) { }
}`
	e, wt := indexedWorktree(t, map[string][]byte{
		"client.cs": []byte(use), "api.cs": []byte(defs),
		"data.cs":   []byte("namespace Data; record Item(int id); record Flag();"),
		"nested.cs": []byte("namespace Other.Data; record Item(int id);"),
	})
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			now := []byte(use + "\n")
			if err := e.ReindexFileIncremental(t.Context(), wt, "client.cs", now, 2, int64(len(now))); err != nil {
				t.Fatal(err)
			}
		}
		argumentTargets(t, e, wt, "Data.Flag", "Data.Item", "Data.Item", "Data.Item", "Data.Flag", "Data.Item", "Data.Flag", "Data.Item", "Data.Flag", "", "")
	}
}

// A parameter-type edit can retain the enclosing method's ID and arity.
// Refresh the inferred destination even in an unchanged caller. Dropping
// the enclosing method must also remove the old name and all candidates.
func TestCSharpArgumentTypeEdit(t *testing.T) {
	const use = `class Client { void Run() { Api.Store(new()); } }`
	const first = `static class Api { public static void Store(Left.Item item) {} }`
	const second = `static class Api { public static void Store(Right.Item item) {} }`
	e, wt := indexedWorktree(t, map[string][]byte{
		"client.cs": []byte(use), "api.cs": []byte(first),
		"left.cs":  []byte("namespace Left; record Item();"),
		"right.cs": []byte("namespace Right; record Item();"),
	})
	argumentTargets(t, e, wt, "Left.Item")
	for i, edit := range []struct{ source, want string }{
		{second, "Right.Item"}, {"static class Api {}", ""}, {first, "Left.Item"},
	} {
		if err := e.ReindexFileIncremental(t.Context(), wt, "api.cs", []byte(edit.source), int64(i+2), int64(len(edit.source))); err != nil {
			t.Fatal(err)
		}
		argumentTargets(t, e, wt, edit.want)
		if edit.want == "" {
			var name string
			var n int
			if err := e.st.DB.QueryRow(`SELECT e.dst_name,count(ec.edge_id)
FROM call_arguments arg JOIN edges e ON e.id=arg.edge_id
 LEFT JOIN edge_candidates ec ON ec.edge_id=arg.edge_id`).Scan(&name, &n); err != nil {
				t.Fatal(err)
			}
			if name != "" || n != 0 {
				t.Fatalf("stale name %q or %d candidates", name, n)
			}
		}
		before := resolveSignature(t, e, wt)
		if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if before != resolveSignature(t, e, wt) {
			t.Fatalf("incremental resolution differs for %q", edit.source)
		}
	}
}

// A bad signature cannot invalidate a different worktree's resolve or
// leave a half-cleared graph in its own worktree.
func TestCSharpArgumentTargetsTransactional(t *testing.T) {
	src := []byte(`record A();
static class Api {
    static void Run() { Api.Store(new()); }
    static void Store(A item) {}
}`)
	e, wt := indexedWorktree(t, map[string][]byte{"api.cs": src})
	other := t.TempDir()
	if err := e.IndexFile(t.Context(), other, "api.cs", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	if err := e.Resolve(t.Context(), other, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	argumentTargets(t, e, other, "A")
	if _, err := e.st.DB.Exec(`UPDATE nodes SET parameters='invalid' WHERE name='Store'
      AND file_id IN (SELECT id FROM files WHERE worktree=?)`, other); err != nil {
		t.Fatal(err)
	}
	before := resolveSignature(t, e, other)
	if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
		t.Fatal(err)
	}
	argumentTargets(t, e, wt, "A")
	if err := e.Resolve(t.Context(), other, noopProgress{}); err == nil {
		t.Fatal("resolve accepted corrupt signature")
	}
	if resolveSignature(t, e, other) != before {
		t.Fatal("other graph changed despite rollback")
	}
}

func TestCSharpUncertainArgumentTargets(t *testing.T) {
	src := []byte(`record A();
static class Api {
    static void Run() {
        Api.Use(new(), new());
        Api.Use(unknown: new());
        Api.Use([new()]);
        Api.Use();
    }
    static void Use(A first, params A[] rest) {}
}`)
	e, wt := indexedWorktree(t, map[string][]byte{"api.cs": src})
	argumentTargets(t, e, wt, "A", "", "", "")
}
