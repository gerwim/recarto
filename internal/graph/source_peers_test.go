package graph

import (
	"fmt"
	"strings"
	"testing"
)

func TestRelatedMembersKeepTheOwnerAndSkipOverloads(t *testing.T) {
	const code = `class Gateway {
  void Activate() {}
  int RetryDelay() { return 1; }
  int Retry(int count) { return count; }
  int Retry(string count) { return 5; }
  int Other(int retry) { return retry; }
}
class Remote { int RetryDelay() { return 9; } }`
	e, wt := indexedWorktree(t, map[string][]byte{"Gate.cs": []byte(code)})
	ctx := t.Context()
	hits, err := e.SymbolsNamed(ctx, wt, []string{"Activate"}, 2)
	if err != nil || len(hits) != 1 {
		t.Fatalf("anchor: %v %v", hits, err)
	}
	lookup := func(wt string, count int) {
		t.Helper()
		got, more, err := e.RelatedMembers(ctx, wt, hits[0], "retry delay", 4)
		if err != nil || len(got) != count || more {
			t.Fatalf("peers: %+v more=%v err=%v", got, more, err)
		}
		if count > 0 && (got[0].QualifiedName != "Gateway.RetryDelay" || got[0].Ref() == "") {
			t.Fatalf("wrong owner: %+v", got)
		}
	}
	lookup(wt, 1)
	lookup(t.TempDir(), 0)
	indexInto(t, e, wt, "Gate.cs", strings.Replace(code, "return 1", "return 2", 1))
	lookup(wt, 0)
}

func TestRelatedMembersAbstainOnIncompleteScope(t *testing.T) {
	var code strings.Builder
	code.WriteString("class Job {\n void Start() {}\n")
	for i := range 80 {
		fmt.Fprintf(&code, " void Retry%d() {}\n", i)
	}
	code.WriteString("}\n")
	e, wt := indexedWorktree(t, map[string][]byte{"Job.cs": []byte(code.String())})
	hits, err := e.SymbolsNamed(t.Context(), wt, []string{"Start"}, 2)
	if err != nil || len(hits) != 1 {
		t.Fatal(err)
	}
	got, more, err := e.RelatedMembers(t.Context(), wt, hits[0], "retry", 4)
	if err != nil || !more || len(got) > 0 {
		t.Errorf("partial scope returned %d results more=%v: %v", len(got), more, err)
	}
}
