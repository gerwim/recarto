package graph

import (
	"strings"
	"testing"
)

func TestCppOverloadCapacity(t *testing.T) {
	const defs = `namespace api {
 int convert(int a) { return a; }
 int convert(int a, int b, int c) { return a+b+c; }
 int join(int n, ...) { return n; }
 template<typename... T> int combine(T... items) { return sizeof...(items); }
 int defaults(int n) { return n; }
 struct Sink {
   int add(int a) {return a;}
   int add(int a, int b) {return a+b;}
   int invoke() {return add(3, 4);}
 };
}`
	const use = `namespace api { int defaults(int n=0); }
 int run(api::Sink sink) {
    auto x = api::convert(1, /* extra */ 2, sink.add(3, 4));
    return api::defaults()+api::join(x,1,2)+api::combine(x,1,2);
 }`
	e, wt := indexedWorktree(t, map[string][]byte{"api.hpp": []byte(defs), "use.cpp": []byte(use)})
	for _, file := range []string{"", "use.cpp", "api.hpp"} {
		if file != "" {
			content := defs + "\n"
			if file == "use.cpp" {
				content = use + "\n"
			}
			if err := e.ReindexFileIncremental(t.Context(), wt, file, []byte(content), 2, int64(len(content))); err != nil {
				t.Fatal(err)
			}
		}
		for _, tc := range []struct {
			name, sig    string
			count, arity int
		}{
			{"convert", "int b, int c", 1, 3},
			{"join", "...", 1, 3},
			{"combine", "T... items", 1, 3},
			{"defaults", "defaults(int n)", 1, 0},
			{"add", "int b", 2, 2},
		} {
			var count, minArgs, maxArgs int
			var sig string
			if err := e.st.DB.QueryRow(`SELECT count(*),coalesce(group_concat(n.signature,'; '),''),coalesce(min(e.arg_count),-1),coalesce(max(e.arg_count),-1)
   FROM edges e JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes n ON n.id=ec.dst_node_id
   WHERE e.kind='calls' AND e.dst_name=?`, tc.name).Scan(&count, &sig, &minArgs, &maxArgs); err != nil {
				t.Fatal(err)
			}
			if count != tc.count || minArgs != tc.arity || maxArgs != tc.arity || strings.Count(sig, tc.sig) != tc.count {
				t.Errorf("after %q: %s has %d candidates %q and %d..%d arguments", file, tc.name, count, sig, minArgs, maxArgs)
			}
		}
	}
}
