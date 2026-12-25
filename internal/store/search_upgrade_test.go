package store_test

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Simulate a v45 cache with the old spelling in both tokenized indexes.
// The upgrade must preserve identities, resolution, and memory, even
// while another worktree still serves its previous index.
func TestSearchUpgradePreservesGraph(t *testing.T) {
	old := openGraphTestStore(t, filepath.Join(t.TempDir(), "cache.db"))
	a, b := &wipeSource{}, &wipeSource{}
	a.set("tasks.go", "package job\n// ReadIDs locates VMs.\nfunc ReadIDs() { Run() }\n")
	a.set("run.go", "package job\nfunc Run() {}\n")
	b.set("links.py", "def print_urls():\n    \"\"\"List all URLs.\"\"\"\n    pass\n")
	reconcile(t, old.e, wtA, a, "same")
	reconcile(t, old.e, wtB, b, "also-same")
	mem, records, ids := seedMemoryRecords(t, old.st)
	db := old.st.DB
	tables := []string{"nodes", "edges", "edge_candidates", "graph_deltas", "node_fts_rows", "nodes_fts_tri", "nodes_fts", "nodes_fts_stem"}
	snapshot := func(table string) []string { return rowsOf(t, db, "SELECT * FROM "+table) }
	want := make(map[string][]string)
	for _, table := range tables {
		want[table] = snapshot(table)
	}
	if len(want["edge_candidates"]) == 0 {
		t.Fatal("expected a resolved call before migration")
	}
	if _, err := db.Exec(`UPDATE nodes_fts SET name='readids read i ds' WHERE name LIKE 'readids%';
UPDATE nodes_fts_stem SET name='readids read i ds', documentation='read ds locates ms' WHERE name LIKE 'readids%';
UPDATE nodes_fts_stem SET documentation='list all ls' WHERE name LIKE 'print_urls%';
ALTER TABLE files DROP COLUMN refresh_terms;
ALTER TABLE nodes DROP COLUMN body_form;
PRAGMA user_version=45;`); err != nil {
		t.Fatal(err)
	}
	if slices.Equal(snapshot("nodes_fts"), want["nodes_fts"]) || slices.Equal(snapshot("nodes_fts_stem"), want["nodes_fts_stem"]) {
		t.Fatal("fixture did not change both indexes")
	}
	up := openGraphTestStore(t, old.st.Path())
	pending := func(want int) {
		t.Helper()
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM files WHERE refresh_terms=1`).Scan(&n); err != nil || n != want {
			t.Fatalf("pending files = %d, want %d: %v", n, want, err)
		}
	}
	pending(3)
	reconcile(t, up.e, wtA, a, "same")
	pending(1)
	if !slices.Equal(snapshot("nodes_fts"), want["nodes_fts"]) {
		t.Fatal("old name fragments retained")
	}
	assertOrdinaryOpenDoesNotReindex(t, up.st)
	reconcile(t, up.e, wtB, b, "also-same")
	pending(0)
	for _, table := range tables {
		if !slices.Equal(snapshot(table), want[table]) {
			t.Errorf("%s differs from the original clean index", table)
		}
	}
	assertMemoryRecordsRecall(t, mem, records, ids)
}

func TestSearchUpgradeRetriesInterruptedWork(t *testing.T) {
	gs := openGraphTestStore(t, filepath.Join(t.TempDir(), "cache.db"))
	src := &wipeSource{}
	src.set("jobs.go", "package p\nfunc LoadIDs() { Run() }\nfunc Run() {}\n")
	reconcile(t, gs.e, wtA, src, "before")
	db := gs.st.DB
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	// Abort after writing the search documents. No half-written terms or
	// freshness stamp may survive.
	exec(`UPDATE files SET refresh_terms=1;
UPDATE nodes_fts SET name='legacy';
UPDATE nodes SET body_form=0;
CREATE TRIGGER stop_refresh BEFORE UPDATE OF refresh_terms ON files
BEGIN SELECT RAISE(ABORT,'interrupt refresh'); END;`)
	if err := gs.e.ReconcileIfStale(t.Context(), wtA, src, "after"); err == nil || !strings.Contains(err.Error(), "interrupt refresh") {
		t.Fatalf("expected a failed refresh, got %v", err)
	}
	if n := len(rowsOf(t, db, "SELECT name FROM nodes_fts WHERE name='legacy'")); n != 2 {
		t.Fatal("partial search terms survived rollback")
	}
	if n := len(rowsOf(t, db, "SELECT id FROM nodes WHERE body_form!=0")); n != 0 {
		t.Fatal("partial body information survived rollback")
	}
	exec("DROP TRIGGER stop_refresh")
	reconcile(t, gs.e, wtA, src, "after")
	if n := len(rowsOf(t, db, "SELECT * FROM files WHERE refresh_terms=1")); n != 0 {
		t.Error("did not resume refresh")
	}
	if n := len(rowsOf(t, db, "SELECT id FROM nodes WHERE body_form!=0")); n != 2 {
		t.Fatal("missing body information after retry")
	}
	// If existing declarations disagree, reindex and resolve the file.
	exec(`UPDATE files SET refresh_terms=1;
UPDATE nodes SET name='stale' WHERE name='Run';`)
	reconcile(t, gs.e, wtA, src, "repair")
	if len(rowsOf(t, db, `SELECT e.id FROM edges e JOIN nodes n ON e.dst_node_id=n.id
WHERE e.kind='calls' AND n.name='Run'`)) != 1 {
		t.Error("incomplete graph was not repaired")
	}
}

// A cache produced after the tokenizer upgrade may contain no plural
// acronyms at all. It still needs to record each implementation body.
func TestSearchUpgradeFrom46PreservesOverloads(t *testing.T) {
	old := openGraphTestStore(t, filepath.Join(t.TempDir(), "cache.db"))
	src := &wipeSource{}
	src.set("parse.ts", `export function parse(x: string): string;
export function parse(x: string) {
	const text = x.trim()
	return text
}`)
	reconcile(t, old.e, wtA, src, "head")
	db := old.st.DB
	snapshot := func() []string {
		return rowsOf(t, db, "SELECT id, start_line, body_form FROM nodes ORDER BY start_line")
	}
	before := snapshot()
	if len(before) != 2 {
		t.Fatalf("expected two declarations: %v", before)
	}
	if _, err := db.Exec("ALTER TABLE nodes DROP COLUMN body_form; PRAGMA user_version=46"); err != nil {
		t.Fatal(err)
	}
	up := openGraphTestStore(t, old.st.Path())
	if slices.Equal(snapshot(), before) {
		t.Fatal("missing implementation in fixture")
	}
	reconcile(t, up.e, wtA, src, "head")
	if after := snapshot(); !slices.Equal(after, before) {
		t.Fatalf("changed overloads: got %v, want %v", after, before)
	}
	assertOrdinaryOpenDoesNotReindex(t, up.st)
}
