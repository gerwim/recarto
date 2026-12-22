package graph

import (
	"maps"
	"testing"
)

func TestCSharpPrivateNameFallback(t *testing.T) {
	const use = `namespace N;
 partial class Box {
     class Nested {
         void Run(dynamic local) { local.Show(); local.Record(); }
     }
 }
 class Client {
     void Run(dynamic remote) {
         remote.Show(); remote.Record(); remote.Reset(); remote.Format();
         remote.Enter(); remote.Extend(); remote.Call();
     }
 }`
	const defs = `namespace N;
 partial class Box {
     private void Show() {}
     void Record() {}
     private static void Reset() {}
     protected internal void Format() {}
     private protected void Enter() {}
 }
 interface IVisible { void Call(); }
 static class PrivateExtensions { static void Extend(this string s) {} }`
	e, wt := indexedWorktree(t, map[string][]byte{
		"calls.cs":   []byte(use),
		"api.cs":     []byte(defs),
		"other.cs":   []byte("namespace Other; partial class Box { void Show() {} }"),
		"generic.cs": []byte("namespace N; partial class Box<T> { void Show() {} }"),
	})
	for _, stage := range []string{"full", "incremental"} {
		if stage == "incremental" {
			now := []byte(use + "\n")
			if err := e.ReindexFileIncremental(t.Context(), wt, "calls.cs", now, 2, int64(len(now))); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct{ name, recv, want string }{
			{"Show", "local", "N.Box.Show"}, {"Record", "local", "N.Box.Record"},
			{"Show", "remote", ""}, {"Record", "remote", ""}, {"Reset", "remote", ""},
			{"Extend", "remote", ""}, {"Call", "remote", "N.IVisible.Call"},
			{"Format", "remote", "N.Box.Format"}, {"Enter", "remote", "N.Box.Enter"},
		} {
			want := map[string]string{}
			if tc.want != "" {
				want[tc.want] = "name"
			}
			if got := candidateTargets(t, e, tc.name, tc.recv); !maps.Equal(got, want) {
				t.Errorf("%s %s.%s got %v, want %v", stage, tc.recv, tc.name, got, want)
			}
		}
		var count int
		if err := e.st.DB.QueryRow(`select count(*) from edge_candidates c join edges e on e.id=c.edge_id where e.dst_name='Show'`).Scan(&count); err != nil || count != 1 {
			t.Errorf("%s Show candidates %d, want one across partial and generic types (%v)", stage, count, err)
		}
	}
}

func TestCSharpVisibilityEdit(t *testing.T) {
	const api = `class Api { private void Send() {} }`
	e, wt := indexedWorktree(t, map[string][]byte{"use.cs": []byte(`class Client { void Run(dynamic client) { client.Send(); } }`), "api.cs": []byte(api)})
	for i, src := range []string{api, "class Api { public void Send() {} }", api} {
		if err := e.ReindexFileIncremental(t.Context(), wt, "api.cs", []byte(src), int64(i+2), int64(len(src))); err != nil {
			t.Fatal(err)
		}
		got := candidateTargets(t, e, "Send", "client")
		if (got["Api.Send"] == "name") != (i == 1) {
			t.Errorf("after %q, got %v", src, got)
		}
		before := resolveSignature(t, e, wt)
		if err := e.Resolve(t.Context(), wt, noopProgress{}); err != nil {
			t.Fatal(err)
		}
		if resolveSignature(t, e, wt) != before {
			t.Fatal("incremental resolution differs from full")
		}
	}
}
