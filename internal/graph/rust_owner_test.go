package graph

import (
	"slices"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

func TestRustSelfKeepsTheEnclosingImplementation(t *testing.T) {
	const base = `
pub struct Frame;
impl Frame {
    pub fn from_code() -> Self { Frame }
    pub fn read(&self) -> u8 { 1 }
    pub fn decode(&self) -> u8 { self.read() }
    pub fn new() -> Self { Self::from_code() }
    pub fn external(&self) -> u8 { self.check() }
}
pub mod other;
mod ext;`
	const other = `
pub struct Frame;
impl Frame {
    pub fn from_code() -> Self { Frame }
    pub fn read(&self) -> u8 { 3 }
    pub fn decode(&self) -> u8 { self.read() }
    pub fn new() -> Self { Self::from_code() }
}`
	const extension = `use crate::Frame;
impl Frame { pub fn check(&self) -> u8 { 8 } }`
	e, wt := indexedWorktree(t, map[string][]byte{"lib.rs": []byte(base), "other.rs": []byte(other), "ext.rs": []byte(extension)})
	check := func(withOther bool) {
		t.Helper()
		rows, err := e.st.DB.Query(`SELECT f.path||':'||caller.name||' -> '||g.path||':'||callee.name
FROM edges e JOIN nodes caller ON caller.id=e.src_node_id JOIN files f ON f.id=caller.file_id
JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes callee ON callee.id=ec.dst_node_id
JOIN files g ON g.id=callee.file_id WHERE e.kind='calls' AND e.dst_recv IN ('self','Self')
ORDER BY 1`)
		if err != nil {
			t.Fatal(err)
		}
		defer storetest.Close(t, rows)
		var got []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			got = append(got, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		want := []string{"lib.rs:decode -> lib.rs:read", "lib.rs:external -> ext.rs:check", "lib.rs:new -> lib.rs:from_code"}
		if withOther {
			want = append(want, "other.rs:decode -> other.rs:read", "other.rs:new -> other.rs:from_code")
		}
		if !slices.Equal(got, want) {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	check(true)
	// Recreate the extra candidates from v62. An unchanged checkout
	// must be repaired without deleting edges or unrelated candidates.
	if _, err := e.st.DB.Exec(`
INSERT INTO edge_candidates(edge_id,dst_node_id,confidence,method)
SELECT e.id,t.id,0.9,'typed' FROM edges e CROSS JOIN nodes t
 WHERE e.kind='calls' AND e.dst_recv IN ('self','Self') AND e.dst_name IN ('read','from_code')
   AND t.name=e.dst_name AND t.kind='method' AND t.file_id<>e.file_id;
UPDATE files SET reparse=5 WHERE path IN ('lib.rs','other.rs');
CREATE TRIGGER keep_edges BEFORE DELETE ON edges BEGIN SELECT RAISE(ABORT,'rewrote edge'); END;
CREATE TRIGGER keep_check BEFORE DELETE ON edge_candidates
 WHEN EXISTS (SELECT 1 FROM edges WHERE id=old.edge_id AND dst_name='check')
 BEGIN SELECT RAISE(ABORT,'rewrote unrelated candidate'); END;`); err != nil {
		t.Fatal(err)
	}
	if err := e.Reconcile(t.Context(), wt, FSSource{Root: wt}); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := e.st.DB.Exec("DROP TRIGGER keep_edges; DROP TRIGGER keep_check;"); err != nil {
		t.Fatal(err)
	}
	for i, src := range []string{"pub struct Other;", other} {
		writeFile(t, wt, "other.rs", src)
		if err := e.ReindexFileIncremental(t.Context(), wt, "other.rs", []byte(src), int64(i+2), int64(len(src))); err != nil {
			t.Fatal(err)
		}
		check(i == 1)
	}
}

func TestRustSelfRetainsPossibleTraitReceivers(t *testing.T) {
	// On a shared reference the trait can supply the call even though
	// a same-named inherent method takes a mutable borrow.
	const src = `
pub struct Counter;
pub trait Change { fn tick(&self) -> u8; }
impl Counter {
    pub fn tick(&mut self) -> u8 { 4 }
    pub fn count(&mut self) -> u8 { self.tick() }
    pub fn shared(&self) -> u8 { self.tick() }
}
impl Change for Counter { fn tick(&self) -> u8 { 5 } }
pub fn through_trait(x: &dyn Change) -> u8 { x.tick() }
`
	e, _ := indexedWorktree(t, map[string][]byte{"lib.rs": []byte(src)})
	// Check declaration lines because both methods are named Counter.tick.
	for caller, line := range map[string]int{"shared": 9, "count": 5, "through_trait": 3} {
		var n int
		if err := e.st.DB.QueryRow(`SELECT count(*) FROM edges e JOIN nodes src ON src.id=e.src_node_id
  JOIN edge_candidates ec ON ec.edge_id=e.id JOIN nodes dst ON dst.id=ec.dst_node_id
  WHERE e.kind='calls' AND src.name=? AND dst.name='tick' AND dst.start_line=?`, caller, line).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Errorf("%s lost target on line %d", caller, line)
		}
	}
}

func TestRustSelfSkipsAlternativeQualifiedImpl(t *testing.T) {
	const src = `
pub struct Window;
#[cfg(target_arch="wasm32")]
impl crate::Window {
    pub fn draw(&self) {}
}
#[cfg(not(target_arch="wasm32"))]
pub mod native {
    use crate::Window;
    impl Window {
        pub fn draw(&self) {}
        pub fn paint(&self) { self.draw() }
    }
}`
	e, _ := indexedWorktree(t, map[string][]byte{"lib.rs": []byte(src)})
	got := callCandidates(t, e)
	if !slices.Equal(got, []string{"native.Window.paint -> native.Window.draw (typed)"}) {
		t.Errorf("unexpected self call alternatives %v", got)
	}
}
