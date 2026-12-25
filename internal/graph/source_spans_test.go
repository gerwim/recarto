package graph

import (
	"fmt"
	"testing"
)

// Insert in reverse source order and assign two declarations to each
// offset. Both lookup paths must break ties by node ID.
func spanFixture(t testing.TB, count int) *Engine {
	t.Helper()
	e := newTestEngine(t)
	for _, name := range []string{"a", "b", "c"} {
		if _, err := e.st.DB.ExecContext(t.Context(), `
INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
VALUES (?1,'work',?1,'go','hash',0,0,0)`, name); err != nil {
			t.Fatal(err)
		}
		if _, err := e.st.DB.ExecContext(t.Context(), `
WITH RECURSIVE seq(i) AS (SELECT ?1-1 UNION ALL SELECT i-1 FROM seq WHERE i>0)
INSERT INTO nodes(id,file_id,kind,name,start_byte,end_byte,start_line,end_line)
SELECT printf('%s%06d',?2,i), ?2, 'function', 'handler', i/2, i/2+1, 1, 1 FROM seq`, count, name); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestSourceSpansRoundRobin(t *testing.T) {
	for _, n := range []int{2, 512, 513} {
		e := spanFixture(t, n)
		for _, paths := range [][]string{{"b", "a"}, {"c", "a", "b"}} {
			byFile, err := sourceSpans(t.Context(), e.st.DB, "work", paths)
			if err != nil || len(byFile) != len(paths) {
				t.Fatalf("files=%d: %v", len(byFile), err)
			}
			for _, path := range paths {
				group := byFile[path]
				if want := min(n, 1536/len(paths)); len(group) != want {
					t.Fatalf("%s: got %d declarations, want %d", path, len(group), want)
				}
				for i, hit := range group {
					if hit.result.NodeID != fmt.Sprintf("%s%06d", path, i) || hit.start != uint(i/2) {
						t.Fatalf("%s #%d: %s at %d", path, i, hit.result.NodeID, hit.start)
					}
				}
			}
		}
	}
}

func TestSourceSpansAwardsLastSlotInFileOrder(t *testing.T) {
	e := spanFixture(t, 513)
	if _, err := e.st.DB.ExecContext(t.Context(), "UPDATE nodes SET is_test=1 WHERE file_id='a' AND start_byte=0"); err != nil {
		t.Fatal(err)
	}
	for _, paths := range [][]string{{"a", "c", "b"}, {"a", "b", "c"}} {
		hits, err := sourceSpans(t.Context(), e.st.DB, "work", paths)
		if err != nil || len(hits["a"]) != 511 || len(hits[paths[1]]) != 513 || len(hits[paths[2]]) != 512 {
			t.Fatalf("lengths a=%d b=%d c=%d for %v: %v", len(hits["a"]), len(hits["b"]), len(hits["c"]), paths, err)
		}
	}
}

func BenchmarkSourceSpans(b *testing.B) {
	for _, n := range []int{160, 512, 513, 4000} {
		b.Run(fmt.Sprint(3*n), func(b *testing.B) {
			e := spanFixture(b, n)
			b.ReportAllocs()
			for b.Loop() {
				if _, err := sourceSpans(b.Context(), e.st.DB, "work", []string{"a", "c", "b"}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
