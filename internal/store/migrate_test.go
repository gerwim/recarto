package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

func TestMigrateCreatesTables(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)

	want := []string{"meta", "memories", "memory_refs", "memory_minhash", "counters", "sessions"}
	for _, tbl := range want {
		var name string
		err := st.DB.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, tbl,
		).Scan(&name)
		if err != nil {
			t.Fatalf("table %q missing: %v", tbl, err)
		}
	}

	var v int
	if err := st.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st1, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	storetest.Close(t, st1)
	// Re-open: must not error or re-run migrations.
	st2, err := Open(p)
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}
	defer storetest.Close(t, st2)
	var v int
	if err := st2.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != schemaVersion {
		t.Fatalf("user_version after reopen = %d, want %d", v, schemaVersion)
	}
}

func TestMemoriesKindConstraint(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	_, err = st.DB.Exec(
		`INSERT INTO memories(id,kind,created_at,updated_at) VALUES('x','bogus',1,1)`)
	if err == nil {
		t.Fatal("expected CHECK constraint to reject invalid kind")
	}
}

func TestMigrateCreatesFTS(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)

	var name string
	err = st.DB.QueryRow(
		`SELECT name FROM sqlite_master WHERE type='table' AND name='memories_fts'`).Scan(&name)
	if err != nil {
		t.Fatalf("memories_fts not created: %v", err)
	}

	var uv int
	if err := st.DB.QueryRow(`PRAGMA user_version`).Scan(&uv); err != nil {
		t.Fatal(err)
	}
	if uv != schemaVersion {
		t.Fatalf("user_version = %d, want %d", uv, schemaVersion)
	}
}

func TestMigrateCreatesGraphTables(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)

	for _, table := range []string{"files", "nodes", "edges", "nodes_fts"} {
		var name string
		err := st.DB.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name = ?`, table).Scan(&name)
		if err != nil {
			t.Fatalf("table %q not created: %v", table, err)
		}
	}
	var v int
	if err := st.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != schemaVersion {
		t.Errorf("user_version = %d, want %d", v, schemaVersion)
	}
}

// TestLatestGraphMigrationRebuildsIndex pins the invariant that every schema bump
// which changes the indexer (parser .scm / FTS content) ships a migration that
// invalidates the derived graph, so a store written by the previous version
// rebuilds on upgrade. Generalized over schemaVersion so future bumps keep it.
func TestLatestGraphMigrationRebuildsIndex(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	// Seed a derived graph index plus its freshness token, exactly as an older
	// indexer (incomplete parser query / un-split FTS) would have left it on disk.
	mustExec(t, st, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
		VALUES('f1','/wt','A.cs','csharp','h',1,1,1)`)
	mustExec(t, st, `INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line)
		VALUES('n1','f1','class','Foo','Foo','',0,1,1,1)`)
	mustExec(t, st, `INSERT INTO nodes_fts(node_id,name,qualified_name) VALUES('n1','Foo','Foo')`)
	mustExec(t, st, `INSERT INTO edges(id,src_node_id,dst_node_id,dst_name,kind,file_id,line)
		VALUES('e1','n1',NULL,'Bar','calls','f1',1)`)
	mustExec(t, st, `INSERT INTO meta(key,value) VALUES('graph_token:/wt','tok')`)
	// Several later migrations wipe the derived graph (v11, and most recently v15's
	// signature backfill). Seed an old user_version so the reopen re-runs that
	// graph-wipe chain and clears the rows seeded above.
	mustExec(t, st, `PRAGMA user_version = 10`)
	storetest.Close(t, st)

	// Reopening with the current binary must invalidate the stale derived graph so
	// the next reconcile rebuilds it with the fixed parser/FTS; memories are kept.
	st2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st2)
	for _, tbl := range []string{"files", "nodes", "edges", "nodes_fts"} {
		var n int
		if err := st2.DB.QueryRow("SELECT COUNT(*) FROM " + tbl).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s not cleared by rebuild migration: %d rows", tbl, n)
		}
	}
	var tokens int
	if err := st2.DB.QueryRow(
		`SELECT COUNT(*) FROM meta WHERE key LIKE 'graph_token:%'`).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens != 0 {
		t.Errorf("graph_token meta not cleared: %d remain", tokens)
	}
}

func TestFTSRowIDMigrationBackfillsExistingRows(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
		VALUES('f1','/wt','A.go','go','h',1,1,1)`)
	mustExec(t, st, `INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line)
		VALUES('n1','f1','function','Foo','Foo','',0,1,1,1)`)
	for _, table := range []string{"nodes_fts", "nodes_fts_stem"} {
		mustExec(t, st, `INSERT INTO `+table+`(node_id,name,qualified_name) VALUES('n1','Foo','Foo')`)
	}
	mustExec(t, st, `INSERT INTO nodes_fts_tri(node_id,content) VALUES('n1','Foo')`)
	mustExec(t, st, `DROP TABLE node_fts_rows`)
	mustExec(t, st, `PRAGMA user_version = 24`)
	if err := migrateOnce(context.Background(), st.DB, migrations[:25]); err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	for _, table := range []string{"nodes_fts", "nodes_fts_stem", "nodes_fts_tri"} {
		var mapped, indexed int64
		if err := st.DB.QueryRow(`SELECT r.fts_rowid, f.rowid FROM node_fts_rows r
			JOIN `+table+` f ON f.node_id=r.node_id WHERE r.node_id='n1'`).
			Scan(&mapped, &indexed); err != nil {
			t.Fatalf("%s mapping not backfilled: %v", table, err)
		}
		if mapped != indexed {
			t.Errorf("%s rowid = %d, mapping = %d", table, indexed, mapped)
		}
	}
}

// TestConstructorLinkMigration pins v27: opening a store built before it drops
// the ctor candidates a C# member call wrongly earned, leaves a real `new` and a
// Python module call alone, and touches no memory.
func TestConstructorLinkMigration(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
		VALUES('f1','/wt','A.cs','csharp','h',1,1,1),('f2','/wt','m.py','python','h',1,1,1)`)
	mustExec(t, st, `INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line)
		VALUES('n1','f1','class','Add','N.Add','',0,1,1,1),('n2','f2','class','Cls','Cls','',0,1,1,1)`)
	for _, e := range []struct{ id, file, src, dst, name, recv string }{
		{"member", "f1", "n1", "n1", "Add", "items"},
		{"new", "f1", "n1", "n1", "Add", ""},
		{"pymod", "f2", "n2", "n2", "Cls", "mod"},
	} {
		mustExec(t, st, fmt.Sprintf(`INSERT INTO edges(id,src_node_id,dst_node_id,dst_name,dst_recv,kind,file_id,line)
			VALUES('%s','%s','%s','%s','%s','calls','%s',1)`, e.id, e.src, e.dst, e.name, e.recv, e.file))
		mustExec(t, st, fmt.Sprintf(`INSERT INTO edge_candidates(edge_id,dst_node_id,confidence,method)
			VALUES('%s','%s',0.45,'ctor')`, e.id, e.dst))
	}
	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,created_at,updated_at)
		VALUES('m1','learning','keep me','memory body',1,1)`)
	mustExec(t, st, `DROP TABLE node_fts_rows`)
	mustExec(t, st, `PRAGMA user_version = 24`)
	if err := migrateOnce(context.Background(), st.DB, migrations[:27]); err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	for _, tc := range []struct {
		edge     string
		cands    int
		bound    bool
		wantWhat string
	}{
		{"member", 0, false, "a C# member call"},
		{"new", 1, true, "a C# new"},
		{"pymod", 1, true, "a Python module call"},
	} {
		var cands int
		if err := st.DB.QueryRow(`SELECT COUNT(*) FROM edge_candidates WHERE edge_id=?`, tc.edge).Scan(&cands); err != nil {
			t.Fatal(err)
		}
		if cands != tc.cands {
			t.Errorf("%s keeps %d ctor candidates, want %d", tc.wantWhat, cands, tc.cands)
		}
		var bound bool
		if err := st.DB.QueryRow(`SELECT dst_node_id IS NOT NULL FROM edges WHERE id=?`, tc.edge).Scan(&bound); err != nil {
			t.Fatal(err)
		}
		if bound != tc.bound {
			t.Errorf("%s binding kept = %v, want %v", tc.wantWhat, bound, tc.bound)
		}
	}
	var title, body string
	if err := st.DB.QueryRow(`SELECT title, body FROM memories WHERE id='m1'`).Scan(&title, &body); err != nil {
		t.Fatal(err)
	}
	if title != "keep me" || body != "memory body" {
		t.Errorf("memory = %q/%q, want it untouched", title, body)
	}
	var v int
	if err := st.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != 27 {
		t.Errorf("user_version = %d, want 27", v)
	}
}

func mustExec(t *testing.T, st *Store, q string) {
	t.Helper()
	if _, err := st.DB.Exec(q); err != nil {
		t.Fatalf("seed exec failed: %v\n%s", err, q)
	}
}

func TestMigrateV9AddsResolutionSchema(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(filepath.Join(dir, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)

	// New tables exist.
	for _, table := range []string{"type_bindings", "edge_candidates"} {
		var name string
		if err := st.DB.QueryRow(
			`SELECT name FROM sqlite_master WHERE type='table' AND name=?`, table).Scan(&name); err != nil {
			t.Fatalf("table %q not created: %v", table, err)
		}
	}
	// edges has the new dst_recv column.
	rows, err := st.DB.Query(`PRAGMA table_info(edges)`)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, rows)
	hasRecv := false
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull, pk int
		var dflt sql.NullString
		if err := rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk); err != nil {
			t.Fatal(err)
		}
		if name == "dst_recv" {
			hasRecv = true
		}
	}
	if !hasRecv {
		t.Error("edges.dst_recv column missing")
	}
}

// TestV9MigrationPreservesMemories pins the standing invariant that a
// graph-invalidating migration NEVER deletes memories/bugs (bugs are memories
// rows with kind='bug') — only the rebuildable code-graph index is wiped.
func TestV9MigrationPreservesMemories(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,created_at,updated_at)
		VALUES('m1','learning','keep me','body',1,1)`)
	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,created_at,updated_at)
		VALUES('b1','bug','a bug','body',1,1)`)
	mustExec(t, st, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
		VALUES('f1','/wt','A.cs','csharp','h',1,1,1)`)
	mustExec(t, st, `INSERT INTO meta(key,value) VALUES('graph_token:/wt','tok')`)
	// v11 is the last graph-rebuilding migration; v12 (todo CHECK widening) is not.
	// Seed just before v11 so the reopen runs a graph wipe and we can assert it
	// preserved memories while clearing the rebuildable graph.
	mustExec(t, st, `PRAGMA user_version = 10`)
	storetest.Close(t, st)

	st2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st2)
	var mem int
	if err := st2.DB.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&mem); err != nil {
		t.Fatal(err)
	}
	if mem != 2 {
		t.Errorf("memories after migration = %d, want 2 (migrations must never delete memories/bugs)", mem)
	}
	var files int
	if err := st2.DB.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if files != 0 {
		t.Errorf("graph not rebuilt: files = %d, want 0", files)
	}
}

func TestMigrateAddsCompactionColumns(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	// The v4 columns must exist and be selectable.
	rows, err := st.DB.Query(`SELECT last_used_epoch, recall_count, archived_epoch FROM memories LIMIT 0`)
	if err != nil {
		t.Fatalf("compaction columns missing: %v", err)
	}
	storetest.Close(t, rows)
}

func TestMigrateV12AllowsTodoAndDone(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)

	// New kind accepted.
	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,created_at,updated_at)
		VALUES('t1','todo','do the thing','body',1,1)`)
	// New status accepted.
	mustExec(t, st, `UPDATE memories SET status='done' WHERE id='t1'`)

	// Old CHECKs still enforced: a bogus kind/status is rejected.
	if _, err := st.DB.Exec(
		`INSERT INTO memories(id,kind,created_at,updated_at) VALUES('x','bogus',1,1)`); err == nil {
		t.Fatal("expected CHECK to still reject an invalid kind")
	}
	if _, err := st.DB.Exec(`UPDATE memories SET status='bogus' WHERE id='t1'`); err == nil {
		t.Fatal("expected CHECK to still reject an invalid status")
	}
}

// TestLatestCheckMigrationPreservesMemoriesAndColumns verifies a writable_schema
// CHECK-widening migration (the latest, always schemaVersion-1 from a freshly
// migrated store) preserves data rows and ALTER-appended columns.
func TestLatestCheckMigrationPreservesMemoriesAndColumns(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,created_at,updated_at)
		VALUES('m1','learning','keep me','body',1,1)`)
	// A column added by an ALTER migration must survive the writable_schema edit.
	mustExec(t, st, `UPDATE memories SET last_used_epoch=7 WHERE id='m1'`)
	mustExec(t, st, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion-1))
	storetest.Close(t, st)

	st2, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st2)
	var epoch int
	if err := st2.DB.QueryRow(`SELECT last_used_epoch FROM memories WHERE id='m1'`).Scan(&epoch); err != nil {
		t.Fatalf("row/column lost after migration: %v", err)
	}
	if epoch != 7 {
		t.Errorf("last_used_epoch = %d, want 7", epoch)
	}
	mustExec(t, st2, `INSERT INTO memories(id,kind,status,created_at,updated_at)
		VALUES('t2','todo','done',1,1)`)
}

// ExpectedSchemaVersion pins the on-disk contract for both fresh stores
// and upgrade tests in the external test package.
const ExpectedSchemaVersion = 77

func TestSchemaVersion(t *testing.T) {
	if schemaVersion != ExpectedSchemaVersion {
		t.Fatalf("schemaVersion = %d, want %d", schemaVersion, ExpectedSchemaVersion)
	}
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	var v int
	if err := st.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
}

func TestMigrationV32IssueTablesAndIdempotency(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO issue_delivery_outbox(occurrence_id, destination, payload, created_at)
		VALUES('occ-1', 'https://sync.example', '{}', 100)`)
	mustExec(t, st, `INSERT INTO issue_occurrences(occurrence_id, issue_id, received_at)
		VALUES('occ-2', 'iss-1', 200)`)
	// Roll back user_version to 31 and reopen to confirm v32 replays idempotently without losing rows.
	mustExec(t, st, `PRAGMA user_version = 31`)
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	st2, err := Open(p)
	if err != nil {
		t.Fatalf("reopen after rollback to 31: %v", err)
	}
	t.Cleanup(func() {
		if err := st2.Close(); err != nil {
			t.Error(err)
		}
	})

	var v, outboxCount, occCount int
	if err := st2.DB.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != schemaVersion {
		t.Fatalf("user_version = %d, want %d", v, schemaVersion)
	}
	if err := st2.DB.QueryRow(`SELECT COUNT(*) FROM issue_delivery_outbox`).Scan(&outboxCount); err != nil {
		t.Fatal(err)
	}
	if err := st2.DB.QueryRow(`SELECT COUNT(*) FROM issue_occurrences`).Scan(&occCount); err != nil {
		t.Fatal(err)
	}
	if outboxCount != 1 || occCount != 1 {
		t.Fatalf("counts = (outbox=%d, occurrences=%d), want (1, 1)", outboxCount, occCount)
	}
}

func TestMigrationV30And1100Compatibility(t *testing.T) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	// Roll back to v29 by dropping v30 table/columns via a fresh v29-like DB,
	// or test replay from v29 by resetting user_version to 29 with v30 absent.
	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,search_text,created_at,updated_at)
		VALUES('m1','learning','T','B','T B',10,20)`)
	mustExec(t, st, `INSERT INTO memory_votes(memory_id,session_id,verdict,reason,at)
		VALUES('m1','s1','verified','',100)`)
	if _, err := st.DB.Exec(`INSERT INTO memory_votes(memory_id,session_id,verdict,reason,at)
		VALUES('m1','s2','invalid','',100)`); err == nil {
		t.Fatal("expected CHECK constraint failure for invalid verdict")
	}

	// Idempotent replay of migration 30 when user_version is set back to 29.
	mustExec(t, st, `PRAGMA user_version = 29`)
	storetest.Close(t, st)

	st2, err := Open(p)
	if err != nil {
		t.Fatalf("reopen from v29: %v", err)
	}
	defer storetest.Close(t, st2)

	var title string
	if err := st2.DB.QueryRow(`SELECT title FROM memories WHERE id='m1'`).Scan(&title); err != nil || title != "T" {
		t.Fatalf("title = %q, err = %v", title, err)
	}

	// 1.10.0-style explicit-column INSERT, SELECT, and DELETE (cascading memory_votes).
	mustExec(t, st2, `INSERT INTO memories(
		id, kind, title, body, search_text, created_at, updated_at,
		branch, worktree, author, source, confidence, reinforcement_count,
		pinned, status, superseded_by, simhash, extra)
		VALUES('m1100','learning','Old','Body','Old Body',1,2,'','','','',1.0,0,0,'active','',0,'{}')`)
	var gotBody string
	if err := st2.DB.QueryRow(`SELECT body FROM memories WHERE id='m1100'`).Scan(&gotBody); err != nil || gotBody != "Body" {
		t.Fatalf("1.10.0 select body = %q, err = %v", gotBody, err)
	}
	mustExec(t, st2, `DELETE FROM memories WHERE id='m1'`)
	var votesLeft int
	if err := st2.DB.QueryRow(`SELECT COUNT(*) FROM memory_votes WHERE memory_id='m1'`).Scan(&votesLeft); err != nil {
		t.Fatal(err)
	}
	if votesLeft != 0 {
		t.Fatalf("memory_votes after parent DELETE = %d, want 0 (ON DELETE CASCADE)", votesLeft)
	}
}

// TestNewLanguageMigrationsResetGraphTokensOnly pins the Rust- and
// Python-support migrations (v23, v24): each clears the graph freshness tokens
// (so the next reconcile indexes the .rs / .py files already on disk) but keeps
// the indexed graph, which no existing language's output changed.
func TestNewLanguageMigrationsResetGraphTokensOnly(t *testing.T) {
	for _, from := range []int{22, 23} {
		t.Run(fmt.Sprintf("from v%d", from), func(t *testing.T) { checkGraphTokenReset(t, from) })
	}
}

func checkGraphTokenReset(t *testing.T, from int) {
	p := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(p)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, st, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
		VALUES('f1','/wt','a.go','go','h',1,1,1)`)
	mustExec(t, st, `INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line)
		VALUES('n1','f1','function','F','F','',0,1,1,1)`)
	mustExec(t, st, `INSERT INTO meta(key,value) VALUES('graph_token:/wt','tok'),('keep','1')`)
	mustExec(t, st, fmt.Sprintf(`PRAGMA user_version = %d`, from))
	defer storetest.Close(t, st)

	if err := migrateOnce(context.Background(), st.DB, migrations[:from+1]); err != nil {
		t.Fatal(err)
	}
	var tokens, nodes, kept int
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM meta WHERE key LIKE 'graph_token:%'`).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM nodes`).Scan(&nodes); err != nil {
		t.Fatal(err)
	}
	if err := st.DB.QueryRow(`SELECT COUNT(*) FROM meta WHERE key='keep'`).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	if tokens != 0 || nodes != 1 || kept != 1 {
		t.Errorf("after migrating from v%d: graph tokens=%d (want 0), nodes=%d (want 1), other meta=%d (want 1)", from, tokens, nodes, kept)
	}
}

func TestV22CreatesMemoryVectorsAndVocab(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	for _, table := range []string{"memory_vectors", "memories_fts_vocab"} {
		var count int
		if err := st.DB.QueryRow(`SELECT count(*) FROM sqlite_master WHERE name=?`, table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("table %s exists %d times, want once", table, count)
		}
	}
	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,created_at,updated_at) VALUES('vector-test','learning','v22needle','body',1,1)`)
	mustExec(t, st, `INSERT INTO memories_fts(memory_id,search_text) VALUES('vector-test','v22needle common')`)
	var docs int
	if err := st.DB.QueryRow(`SELECT doc FROM memories_fts_vocab WHERE term='v22needle'`).Scan(&docs); err != nil {
		t.Fatal(err)
	}
	if docs != 1 {
		t.Fatalf("vocabulary doc count = %d, want 1", docs)
	}
	mustExec(t, st, `INSERT INTO memory_vectors(memory_id,model,source_at,vec) VALUES('vector-test','test',1,X'00000000')`)
	mustExec(t, st, `DELETE FROM memories WHERE id='vector-test'`)
	var vectors int
	if err := st.DB.QueryRow(`SELECT count(*) FROM memory_vectors WHERE memory_id='vector-test'`).Scan(&vectors); err != nil {
		t.Fatal(err)
	}
	if vectors != 0 {
		t.Fatalf("cascaded vectors = %d, want 0", vectors)
	}
}

// TestMigrateV17AllowsFeedbackAndResolved mirrors TestMigrateV12AllowsTodoAndDone:
// the widened CHECKs admit the new kind/status while still rejecting bogus values.
func TestMigrateV17AllowsFeedbackAndResolved(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)

	mustExec(t, st, `INSERT INTO memories(id,kind,title,body,created_at,updated_at)
		VALUES('f1','feedback','search_content rejected query','body',1,1)`)
	mustExec(t, st, `UPDATE memories SET status='resolved' WHERE id='f1'`)

	if _, err := st.DB.Exec(
		`INSERT INTO memories(id,kind,created_at,updated_at) VALUES('x','bogus',1,1)`); err == nil {
		t.Fatal("expected CHECK to still reject an invalid kind")
	}
	if _, err := st.DB.Exec(`UPDATE memories SET status='bogus' WHERE id='f1'`); err == nil {
		t.Fatal("expected CHECK to still reject an invalid status")
	}
}

func TestV19CreatesGraphDeltas(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	ctx := context.Background()
	if _, err := st.DB.ExecContext(ctx,
		`INSERT INTO graph_deltas(id, worktree, path, qualified_name, kind, change, at)
		 VALUES ('d1', '/wt', 'a.go', 'Target', 'function', 'added', 1)`); err != nil {
		t.Fatalf("graph_deltas not usable after migration: %v", err)
	}
	if _, err := st.DB.ExecContext(ctx,
		`INSERT INTO graph_deltas(id, worktree, path, qualified_name, kind, change, at)
		 VALUES ('d2', '/wt', 'a.go', 'Target', 'function', 'renamed', 1)`); err == nil {
		t.Fatal("CHECK constraint must reject unknown change values")
	}
}

func TestMigrationV31WipesGraphPreservesPreciousAnd1100Compat(t *testing.T) {
	for _, from := range []int{29, 30} {
		t.Run(fmt.Sprintf("from_v%d", from), func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "store.db")
			db, err := sql.Open("sqlite", p)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			if err := migrateOnce(ctx, db, migrations[:from]); err != nil {
				t.Fatal(err)
			}
			// Seed derived graph + graph meta keys + all precious tables.
			for _, q := range []string{
				`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at) VALUES('f1','/wt','a.go','go','h',1,1,1)`,
				`INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line) VALUES('n1','f1','function','Foo','Foo','',0,1,1,1)`,
				`INSERT INTO nodes_fts(node_id,name,qualified_name) VALUES('n1','Foo','Foo')`,
				`INSERT INTO node_fts_rows(fts_rowid,node_id) VALUES(1,'n1')`,
				`INSERT INTO meta(key,value) VALUES('graph_token:/wt','tok'),('arch_cache:/wt','{}'),('graph_built:/wt','1'),('keep_meta','yes')`,
				`INSERT INTO memories(id,kind,title,body,created_at,updated_at) VALUES('m1','learning','keep','body',10,10)`,
				`INSERT INTO memory_refs(memory_id,ref_type,ref_value) VALUES('m1','file','a.go')`,
				`INSERT INTO sessions(id,agent,started_at) VALUES('s1','agent',10)`,
				`INSERT INTO counters(scope,metric,value) VALUES('repo','hits',5)`,
				`INSERT INTO graph_deltas(id,worktree,path,qualified_name,kind,change,at) VALUES('d1','/wt','a.go','Foo','function','added',10)`,
			} {
				if _, err := db.ExecContext(ctx, q); err != nil {
					t.Fatalf("seed %q: %v", q, err)
				}
			}
			if from >= 30 {
				if _, err := db.ExecContext(ctx,
					`INSERT INTO memory_votes(memory_id,session_id,verdict,reason,at) VALUES('m1','s1','verified','',10)`); err != nil {
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}

			// Upgrade to v31 via store.Open.
			st, err := Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer storetest.Close(t, st)

			// Derived graph and graph meta keys must be wiped.
			for _, tbl := range []string{"files", "nodes", "nodes_fts", "node_fts_rows"} {
				var n int
				if err := st.DB.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != 0 {
					t.Errorf("%s has %d rows after v31 upgrade, want 0", tbl, n)
				}
			}
			var graphMeta int
			if err := st.DB.QueryRow(`SELECT COUNT(*) FROM meta WHERE key GLOB 'graph_token:*' OR key GLOB 'arch_cache:*' OR key GLOB 'graph_built:*'`).Scan(&graphMeta); err != nil {
				t.Fatal(err)
			}
			if graphMeta != 0 {
				t.Errorf("graph meta keys = %d, want 0", graphMeta)
			}

			// Precious tables must survive intact.
			for _, tc := range []struct {
				tbl  string
				want int
			}{
				{"memories", 1}, {"memory_refs", 1}, {"sessions", 1}, {"counters", 1}, {"graph_deltas", 1},
			} {
				var n int
				if err := st.DB.QueryRow(`SELECT COUNT(*) FROM ` + tc.tbl).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != tc.want {
					t.Errorf("precious table %s rows = %d, want %d", tc.tbl, n, tc.want)
				}
			}
			if from >= 30 {
				var n int
				if err := st.DB.QueryRow(`SELECT COUNT(*) FROM memory_votes`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n != 1 {
					t.Errorf("memory_votes rows = %d, want 1", n)
				}
			}
			var keepMeta string
			if err := st.DB.QueryRow(`SELECT value FROM meta WHERE key='keep_meta'`).Scan(&keepMeta); err != nil || keepMeta != "yes" {
				t.Errorf("keep_meta = %q, err=%v", keepMeta, err)
			}

			// New columns exist with default ''.
			var ah string
			if err := st.DB.QueryRow(`SELECT anchor_hash FROM memory_refs WHERE memory_id='m1'`).Scan(&ah); err != nil || ah != "" {
				t.Errorf("memory_refs.anchor_hash = %q, err=%v", ah, err)
			}

			// 1.10.0 rollback compatibility: explicit-column INSERT/SELECT without new columns succeeds.
			if _, err := st.DB.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at) VALUES('f2','/wt','b.go','go','h2',2,2,2)`); err != nil {
				t.Fatalf("1.10.0-style files insert failed: %v", err)
			}
			if _, err := st.DB.Exec(`INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line) VALUES('n2','f2','function','Bar','Bar','',0,1,1,1)`); err != nil {
				t.Fatalf("1.10.0-style nodes insert failed: %v", err)
			}
			if _, err := st.DB.Exec(`INSERT INTO memory_refs(memory_id,ref_type,ref_value) VALUES('m1','symbol','Bar')`); err != nil {
				t.Fatalf("1.10.0-style memory_refs insert failed: %v", err)
			}
			var gotID string
			if err := st.DB.QueryRow(`SELECT id FROM memories WHERE id='m1'`).Scan(&gotID); err != nil || gotID != "m1" {
				t.Fatalf("1.10.0-style memories select failed: %v", err)
			}
		})
	}
}

func TestMigrationV34PreservesExistingGraph(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := migrateOnce(t.Context(), db, migrations[:33]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
VALUES ('f','/repo','foo.go','go','hash',1,1,1);
INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line)
VALUES ('n1','f','function','Foo','Foo','',0,1,1,1), ('n2','f','function','Bar','Bar','',2,3,2,2);
INSERT INTO edges(id,src_node_id,dst_node_id,kind,file_id,line)
VALUES ('e','n1','n2','calls','f',1);
INSERT INTO edge_candidates(edge_id,dst_node_id,confidence,method)
VALUES ('e','n1',0.2,'name'), ('e','n2',0.9,'typed');
INSERT INTO meta(key,value) VALUES ('graph_token:/repo','indexed');
INSERT INTO memories(id,kind,title,body,created_at,updated_at)
VALUES ('m1','learning','keep','body',10,10);`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:34]); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM edge_candidates WHERE edge_id='e' AND dst_node_id='n1' AND confidence=0.2 AND method='name'`,
		`SELECT count(*) FROM edge_candidates WHERE edge_id='e' AND dst_node_id='n2' AND confidence=0.9 AND method='typed'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/repo' AND value='indexed'`,
		`SELECT count(*) FROM memories WHERE id='m1' AND title='keep'`,
	} {
		if got := scalar(t, db, query); got != 1 {
			t.Errorf("%s returned %d results", query, got)
		}
	}
	// Older writers can still insert string identifiers. The new primary
	// key and sparse destination index must preserve both FK actions.
	if _, err := db.Exec(`
INSERT INTO edges(id,src_node_id,dst_node_id,kind,file_id,line)
VALUES ('legacy-edge','n1','n2','calls','f',1);
DELETE FROM nodes WHERE id='n2';`); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, db, "SELECT count(*) FROM edges WHERE dst_node_id IS NULL"); got != 2 {
		t.Errorf("cleared targets = %d, want 2", got)
	}
	if got := scalar(t, db, "SELECT count(*) FROM edge_candidates"); got != 1 {
		t.Errorf("candidates after deleting a target = %d, want 1", got)
	}
	if _, err := db.Exec("DELETE FROM edges WHERE id='e'"); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, db, "SELECT count(*) FROM edge_candidates"); got != 0 {
		t.Errorf("candidates after deleting the edge = %d, want 0", got)
	}
}

func TestMigrationV36RefreshesOnlyDerivedVectors(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	if err := migrateOnce(ctx, db, migrations[:35]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memories(id,kind,title,body,created_at,updated_at)
        VALUES ('m1','learning','keep','text',123,123);
        INSERT INTO memory_vectors(memory_id,model,source_at,vec) VALUES ('m1','old',123,X'00000000');
        INSERT INTO meta(key,value) VALUES ('graph_token:/repo','indexed');
        INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
        VALUES ('f','/repo','foo.go','go','hash',1,1,1);`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(ctx, db, migrations[:36]); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM files WHERE id='f'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/repo' AND value='indexed'`,
		`SELECT count(*) FROM memories WHERE id='m1' AND title='keep' AND body='text'`,
	} {
		if got := scalar(t, db, query); got != 1 {
			t.Errorf("%s returned %d results", query, got)
		}
	}
	if got := scalar(t, db, `SELECT count(*) FROM memory_vectors`); got != 0 {
		t.Errorf("retained %d unverified vectors", got)
	}
	const revision = `SELECT revision FROM memory_vector_state WHERE id=1`
	before := scalar(t, db, revision)
	if _, err := db.Exec(`UPDATE memories SET last_used_epoch=2, recall_count=recall_count+1`); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, db, revision); got != before {
		t.Errorf("recall stamp changed revision: %d -> %d", before, got)
	}
	if _, err := db.Exec(`UPDATE memories SET title='revision'`); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, db, revision); got != before+1 {
		t.Errorf("edit revision: %d -> %d", before, got)
	}
}

func TestMigrationV37RetainsStaticVectors(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	if err := migrateOnce(ctx, db, migrations[:36]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO memories(id,kind,title,body,created_at,updated_at)
	    VALUES ('m1','learning','keep','text',123,123);
	    INSERT INTO memory_vectors(memory_id,model,source_at,vec) VALUES ('m1','fast',123,X'01000000')`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(ctx, db, migrations[:37]); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, db, `SELECT count(*) FROM memory_vectors
	    WHERE model='fast' AND source_at=123 AND vec=X'01000000'
	    AND context_model IS NULL AND context_vec IS NULL`); got != 1 {
		t.Error("existing first-pass vector was not preserved")
	}
	if _, err := db.Exec(`UPDATE memory_vectors SET context_model='second',context_vec=X'01000000';
	    UPDATE memories SET body='new text' WHERE id='m1'`); err != nil {
		t.Fatal(err)
	}
	if got := scalar(t, db, `SELECT count(*) FROM memory_vectors`); got != 0 {
		t.Error("same-clock edit kept derived vectors")
	}
}

func TestMigrationV38IndexesExistingDiagnosesAndPreservesHistory(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := t.Context()
	if err := migrateOnce(ctx, db, migrations[:37]); err != nil {
		t.Fatal(err)
	}
	// The first full page has no usable diagnosis. Still visit later rows.
	if _, err := db.Exec(`WITH RECURSIVE seq(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM seq WHERE i<128)
	  INSERT INTO memories(id,kind,title,body,search_text,created_at,updated_at,extra)
	  SELECT 'old-'||i,'bug','old','body','old body',1,1,'{"root_cause":42}' FROM seq;
	  INSERT INTO memories(id,kind,title,body,search_text,created_at,updated_at,status,extra) VALUES
	    ('active','bug','Blocked','retry','blocked retry scope',111,222,'active','{"root_cause":"CfgLock","other":"ignored"}'),
	    ('archive','bug','old','body','old body',2,2,'archived','{"root_cause":"CfgLock"}'),
	    ('note','learning','note','keep','note keep',3,3,'active','{"root_cause":"ignored"}');
	  INSERT INTO memory_vectors(memory_id,model,source_at,vec) VALUES
	    ('active','old',222,X'00000000'),('note','old',3,X'00000000');
	  INSERT INTO memories_fts(memory_id,search_text)
	    SELECT id,search_text FROM memories WHERE status='active'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := db.Exec(`PRAGMA user_version=37`); err != nil {
			t.Fatal(err)
		}
		if err := migrateOnce(ctx, db, migrations[:38]); err != nil {
			t.Fatal(err)
		}
		if got := scalar(t, db, `SELECT count(*) FROM memories WHERE id='active' AND title='Blocked'
			AND body='retry' AND search_text='blocked retry scope cfglock cfg config lock'
			AND created_at=111 AND updated_at=222 AND extra='{"root_cause":"CfgLock","other":"ignored"}'`); got != 1 {
			t.Fatal("upgrade changed the bug history or lost an indexed term")
		}
		if got := scalar(t, db, `SELECT count(*) FROM memories WHERE search_text LIKE '%cfglock%'`); got != 2 {
			t.Errorf("backfilled %d diagnoses, want 2", got)
		}
		if got := scalar(t, db, `SELECT count(*) FROM memories_fts WHERE memories_fts MATCH 'cfglock'`); got != 1 {
			t.Errorf("indexed %d active diagnoses, want 1", got)
		}
		if got := scalar(t, db, `SELECT count(*) FROM memories_fts WHERE memories_fts MATCH 'ignored'`); got != 0 {
			t.Error("indexed unrelated metadata")
		}
		if got := scalar(t, db, `SELECT count(*) FROM memory_vectors WHERE memory_id='active'`); got != 0 {
			t.Error("old bug vector survived")
		}
		if got := scalar(t, db, `SELECT count(*) FROM memory_vectors WHERE memory_id='note'`); got != 1 {
			t.Error("unrelated vector was dropped")
		}
	}
}

func TestMigrationV48TargetsOnlyAffectedWorktrees(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:47]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at) VALUES
        ('a','/web','a.js','javascript','h',1,1,1),
        ('b','/web','b.ts','typescript','h',1,1,1),
        ('c','/web','c.go','go','h',1,1,1),
        ('d','/api','d.graphql','graphql','h',1,1,1),
        ('e','/cli','e.rs','rust','h',1,1,1);
        INSERT INTO meta(key,value) VALUES ('graph_token:/web','web'), ('graph_token:/api','api'), ('graph_token:/cli','cli');
        INSERT INTO memories(id,kind,title,body,created_at,updated_at) VALUES ('m1','learning','keep','text',123,123);`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:48]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM files WHERE reparse=1 AND id NOT IN ('a','b','d')`,
		`SELECT count(*) FROM files WHERE reparse=0 AND id NOT IN ('c','e')`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/cli' AND value<>'cli'`,
		`SELECT count(*) FROM meta WHERE key IN ('graph_token:/web','graph_token:/api') AND value NOT LIKE 'v47:%'`,
	} {
		if got := scalar(t, db, q); got != 0 {
			t.Errorf("%s matched %d", q, got)
		}
	}
	if scalar(t, db, "SELECT count(*) FROM files") != 5 || scalar(t, db, "SELECT count(*) FROM memories WHERE id='m1'") != 1 {
		t.Error("lost data during parser upgrade")
	}
}

func TestMigrationV49KeepsGraphAndSchedulesSourceIndex(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:48]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at) VALUES
        ('a','/src','a.rs','rust','h',1,1,1);
        INSERT INTO meta(key,value) VALUES ('graph_token:/src','src'), ('graph_token:/other','other');
        INSERT INTO memories(id,kind,title,body,created_at,updated_at) VALUES ('m1','learning','keep','text',123,123);`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:49]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM files WHERE id='a' AND source_rowid IS NULL AND reparse=0 AND refresh_terms=0`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/src' AND value='v48:src'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='other'`,
		`SELECT count(*) FROM memories WHERE id='m1'`,
	} {
		if got := scalar(t, db, q); got != 1 {
			t.Errorf("%s matched %d", q, got)
		}
	}
}

func TestMigrationV50QueuesAndInvalidatesSemanticDocuments(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:49]); err != nil {
		t.Fatal(err)
	}
	exec := func(q string) {
		t.Helper()
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	assertCount := func(want int, q string) {
		t.Helper()
		if got := scalar(t, db, q); got != want {
			t.Errorf("%s matched %d, want %d", q, got, want)
		}
	}
	exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
        VALUES ('a','/src','a.rs','rust','h',1,1,1);
        INSERT INTO meta(key,value) VALUES ('graph_token:/src','src');
        INSERT INTO memories(id,kind,title,body,created_at,updated_at) VALUES ('m1','learning','keep','text',123,123);`)
	if err := migrateOnce(t.Context(), db, migrations[:50]); err != nil {
		t.Fatal(err)
	}
	assertCount(1, `SELECT count(*) FROM files WHERE id='a' AND reparse=0 AND refresh_terms=0`)
	assertCount(1, `SELECT count(*) FROM meta WHERE key='graph_token:/src' AND value='src'`)
	assertCount(1, `SELECT count(*) FROM memories WHERE id='m1'`)
	exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at)
        VALUES ('b','/other','a.rs','rust','h',1,1,1)`)
	assertCount(2, `SELECT count(*) FROM semantic_files WHERE path='a.rs' AND recipe IS NULL AND documents IS NULL`)

	// A writer unaware of the document index can touch, update, replace
	// or delete a file. Only a touch should retain the previous payload.
	exec(`UPDATE semantic_files SET recipe='r', documents=x'01';
        UPDATE files SET mtime=2 WHERE id='a'`)
	assertCount(2, `SELECT count(*) FROM semantic_files WHERE recipe='r' AND documents=x'01'`)
	exec(`UPDATE files SET content_hash='h2' WHERE id='a'`)
	assertCount(1, `SELECT count(*) FROM semantic_files WHERE worktree='/src' AND recipe IS NULL AND documents IS NULL`)
	exec(`UPDATE semantic_files SET recipe='r', documents=x'01';
        UPDATE files SET path='a.go', language='go' WHERE id='a'`)
	assertCount(1, `SELECT count(*) FROM semantic_files WHERE worktree='/src' AND path='a.go' AND language='go' AND recipe IS NULL AND documents IS NULL`)
	exec(`DELETE FROM files WHERE id='a'`)
	assertCount(1, `SELECT count(*) FROM semantic_files`)
	assertCount(1, `SELECT count(*) FROM semantic_files WHERE worktree='/other' AND recipe='r' AND documents=x'01'`)
}

func TestMigrationV51SchedulesLoopRefresh(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:50]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,reparse) VALUES
		('a','/src','a.c','c','h',1,1,1,0),
		('b','/src','b.cc','cpp','h',1,1,1,0),
		('c','/src','c.h','c','h',1,1,1,1),
		('d','/cli','d.go','go','h',1,1,1,0);
		INSERT INTO meta(key,value) VALUES ('graph_token:/src','src'), ('graph_token:/cli','cli');
		INSERT INTO memories(id,kind,title,body,created_at,updated_at) VALUES ('m1','learning','keep','text',123,123);`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:51]); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM files WHERE id IN ('a','b') AND reparse=2`:             2,
		`SELECT count(*) FROM files WHERE id='c' AND reparse=1`:                      1,
		`SELECT count(*) FROM files WHERE id='d' AND reparse=0`:                      1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/src' AND value='v50:src'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/cli' AND value='cli'`:     1,
		`SELECT count(*) FROM memories WHERE id='m1'`:                                1,
	} {
		if got := scalar(t, db, query); got != want {
			t.Errorf("%s matched %d, want %d", query, got, want)
		}
	}
}

func TestMigrationV52PreservesEarlierRefreshes(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:51]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('old','/src','a.go','go','h',1,1,1,1,0),
 ('new','/src','b.c','c','h',1,1,1,0,2),
 ('plain','/cli','a.rs','rust','h',1,1,1,0,0);
 INSERT INTO meta(key,value) VALUES ('graph_token:/src','src'), ('graph_token:/cli',''), ('graph_token:/other','ok');`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:52]); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`SELECT count(*) FROM files WHERE id='old' AND refresh_terms=1`,
		`SELECT count(*) FROM files WHERE id='new' AND reparse=2 AND refresh_terms=2`,
		`SELECT count(*) FROM files WHERE id='plain' AND refresh_terms=2`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/src' AND value='v51:src'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/cli' AND value=''`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`,
	} {
		if count := scalar(t, db, query); count != 1 {
			t.Errorf("%s matched %d, want 1", query, count)
		}
	}
}

func TestMigrationV53ClassifiesRustTestModules(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:52]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms) VALUES
 ('root','/src','tests.rs','rust','h',1,1,1,0),
 ('child','/lib','src/cli/Tests.rs','rust','h',1,1,1,2),
 ('ordinary','/src','contests.rs','rust','h',1,1,1,0),
 ('command','/src','bin/test.rs','rust','h',1,1,1,0);
 INSERT INTO nodes(id,file_id,kind,name,qualified_name,signature,start_byte,end_byte,start_line,end_line)
 SELECT id,id,'function','helper','helper','',0,1,1,1 FROM files;
 INSERT INTO source_fts(rowid,tags) VALUES (10,'before'),(11,'unrelated');
 UPDATE files SET source_rowid=10 WHERE id='root';
 UPDATE files SET source_rowid=11 WHERE id='ordinary';
 INSERT INTO meta VALUES ('graph_token:/src','old'),('graph_token:/lib','wait'),('graph_token:/else','keep');
 UPDATE semantic_files SET recipe='old',documents=x'ff' WHERE worktree='/src';`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:53]); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM nodes WHERE id IN ('root','child') AND is_test=1`:                              2,
		`SELECT count(*) FROM nodes WHERE id IN ('ordinary','command') AND is_test=0`:                        2,
		`SELECT count(*) FROM semantic_files WHERE path='tests.rs' AND recipe IS NULL AND documents IS NULL`: 1,
		`SELECT count(*) FROM semantic_files WHERE documents=x'ff'`:                                          2,
		`SELECT count(*) FROM semantic_files WHERE worktree='/lib' AND recipe IS NULL`:                       1,
		`SELECT count(*) FROM files WHERE id='root' AND source_rowid IS NULL AND refresh_terms=0`:            1,
		`SELECT count(*) FROM source_fts WHERE source_fts MATCH 'before'`:                                    0,
		`SELECT count(*) FROM source_fts WHERE source_fts MATCH 'unrelated'`:                                 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/src' AND value='v52:old'`:                         1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v52:wait'`:                        1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/else' AND value='keep'`:                           1,
		`SELECT count(*) FROM files WHERE id='child' AND refresh_terms=2 AND reparse=0`:                      1,
	} {
		var got int
		if err := db.QueryRow(query).Scan(&got); err != nil || got != want {
			t.Errorf("%s: got %d want %d %v", query, got, want, err)
		}
	}
}

func TestMigrationV54QueuesOnlyScriptModules(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:53]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('js','/repo','x.js','javascript','h',1,1,1,0,0),
 ('ts','/repo','src/main.ts','typescript','h',1,1,1,2,0),
 ('jsx','/repo','view.tsx','tsx','h',1,1,1,0,0),
 ('old','/repo','old.js','javascript','h',1,1,1,0,1),
 ('next','/other','demo.go','go','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/repo','clean'),('graph_token:/other','skip');`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:54]); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]int{
		`SELECT count(*) FROM files WHERE reparse=3`:                                    3,
		`SELECT count(*) FROM files WHERE id='ts' AND reparse=3 AND refresh_terms=2`:    1,
		`SELECT count(*) FROM files WHERE id='old' AND reparse=1`:                       1,
		`SELECT count(*) FROM files WHERE id='next' AND reparse=0`:                      1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/repo' AND value='v53:clean'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='skip'`:     1,
	} {
		if got := scalar(t, db, query); got != want {
			t.Errorf("%s matched %d, want %d", query, got, want)
		}
	}
}

func TestMigrationV55AddsPythonBindingsWithoutRewritingModules(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:54]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms) VALUES
 ('py','/repo','pkg/lib.py','python','h',1,1,1,2),
 ('js','/web','calc.js','javascript','h',1,1,1,0);
 INSERT INTO nodes(id,file_id,kind,name,qualified_name,start_byte,end_byte,start_line,end_line)
 VALUES ('n','js','function','sum','sum',0,10,1,1);
 INSERT INTO module_exports VALUES('js','sum','n');
 INSERT INTO edges(id,src_node_id,dst_name,kind,file_id,line) VALUES ('e','n','add','calls','js',1);
 INSERT INTO module_calls VALUES ('e','math','add');
 INSERT INTO meta VALUES('graph_token:/repo','before'),('graph_token:/web','ok');`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:55]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM files WHERE id='py' AND reparse=3 AND refresh_terms=2`,
		`SELECT count(*) FROM files WHERE id='js' AND reparse=0`,
		`SELECT count(*) FROM module_exports WHERE name='sum' AND node_id='n' AND uncertain=0`,
		`SELECT count(*) FROM module_calls WHERE edge_id='e' AND name='add' AND package_key=''`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/repo' AND value='v54:before'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/web' AND value='ok'`,
	} {
		if got := scalar(t, db, q); got != 1 {
			t.Errorf("%s matched %d, want 1", q, got)
		}
	}
}

func TestGoPackageAndValueMigrations(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:55]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('go','/repo','pkg/lib.go','go','h',1,1,1,2,0),
 ('old','/repo','old.go','go','h',1,1,1,0,1),
 ('js','/web','calc.js','javascript','h',1,1,1,0,0);
 INSERT INTO meta VALUES('graph_token:/repo','before'),('graph_token:/web','ok');`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:56]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM files WHERE id='go' AND reparse=3 AND refresh_terms=2`,
		`SELECT count(*) FROM files WHERE id='old' AND reparse=1`,
		`SELECT count(*) FROM files WHERE id='js' AND reparse=0`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/repo' AND value='v55:before'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/web' AND value='ok'`,
	} {
		if got := scalar(t, db, q); got != 1 {
			t.Errorf("%s matched %d, want 1", q, got)
		}
	}
	// One worktree completed the old package refresh, another has
	// pending work. A syntax-only pass must preserve the older reasons.
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at) VALUES
 ('done','/done','calc.go','go','h',1,1,1);
 INSERT INTO meta VALUES('graph_token:/done','finished');`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:57]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM files WHERE id='done' AND reparse=4`,
		`SELECT count(*) FROM files WHERE id='go' AND reparse=3 AND refresh_terms=2`,
		`SELECT count(*) FROM files WHERE id='old' AND reparse=1`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/repo' AND value='v55:before'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/done' AND value='v56:finished'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/web' AND value='ok'`,
	} {
		if got := scalar(t, db, q); got != 1 {
			t.Errorf("%s matched %d, want 1", q, got)
		}
	}
}

func TestRustReceiverMigration(t *testing.T) {
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrateOnce(t.Context(), db, migrations[:57]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('lib','/lib','lib.rs','rust','h',1,1,1,2,0),
 ('old','/lib','old.rs','rust','h',1,1,1,0,1),
 ('flat','/cli','main.rs','rust','h',1,1,1,0,0),
 ('py','/cli','other.py','python','h',1,1,1,0,0);
 INSERT INTO nodes(id, file_id,kind,name,start_byte,end_byte,start_line,end_line)
 VALUES ('a','lib','impl','Thing',0,10,1,1),('b','old','impl','Box',0,10,1,1),
        ('c','flat','struct','Only',0,10,1,1),('d','py','class','Other',0,10,1,1);
 INSERT INTO meta VALUES('graph_token:/lib','current'),('graph_token:/cli','ok');`); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:58]); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`SELECT count(*) FROM files WHERE id='lib' AND reparse=5 AND refresh_terms=2`,
		`SELECT count(*) FROM files WHERE id='old' AND reparse=1`,
		`SELECT count(*) FROM files WHERE id='flat' AND reparse=0`,
		`SELECT count(*) FROM files WHERE id='py' AND reparse=0`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v57:current'`,
		`SELECT count(*) FROM meta WHERE key='graph_token:/cli' AND value='ok'`,
	} {
		if got := scalar(t, db, q); got != 1 {
			t.Errorf("%s matched %d, want 1", q, got)
		}
	}
}

// Check a single schema step with a fixture in the preceding format.
// Include graph tokens and unrelated worktrees in the postconditions.
func checkGraphMigration(t *testing.T, version int, fixture string, counts map[string]int) {
	t.Helper()
	db, err := openPool(filepath.Join(t.TempDir(), "store.db"), 1000)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, db)
	if err := migrateOnce(t.Context(), db, migrations[:version-1]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fixture); err != nil {
		t.Fatal(err)
	}
	if err := migrateOnce(t.Context(), db, migrations[:version]); err != nil {
		t.Fatal(err)
	}
	for q, want := range counts {
		if got := scalar(t, db, q); got != want {
			t.Errorf("%s matched %d, want %d", q, got, want)
		}
	}
}

func TestTemplateHeaderMigration(t *testing.T) {
	checkGraphMigration(t, 59, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('header','/lib','src/defs.h','c','h',1,1,1,2,0),
 ('old','/lib','old.h','c','h',1,1,1,0,2),
 ('cpp','/other','box.h','cpp','h',1,1,1,0,0),
 ('objc','/other','main.h','objc','h',1,1,1,0,0),
 ('c','/other','impl.c','c','h',1,1,1,0,0);
 INSERT INTO meta VALUES('graph_token:/lib','current'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE id='header' AND reparse=6 AND refresh_terms=2`: 1,
		`SELECT count(*) FROM files WHERE id='old' AND reparse=2`:                        1,
		`SELECT count(*) FROM files WHERE worktree='/other' AND reparse=0`:               3,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v58:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
	})
}

func TestScriptForwardingMigration(t *testing.T) {
	checkGraphMigration(t, 60, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('tsx','/web','src/view.tsx','tsx','h',1,1,1,2,0),
 ('js','/web','src/index.js','javascript','h',1,1,1,0,0),
 ('ts','/lib','src/api.ts','typescript','h',1,1,1,0,0),
 ('old','/lib','client.ts','typescript','h',1,1,1,0,3),
 ('header','/other','box.h','c','h',1,1,1,0,6),
 ('py','/other','main.py','python','h',1,1,1,0,0);
 INSERT INTO meta VALUES('graph_token:/web','a'),('graph_token:/lib','b'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE reparse=7`:                                      3,
		`SELECT count(*) FROM files WHERE id='tsx' AND refresh_terms=2`:                   1,
		`SELECT count(*) FROM files WHERE id='old' AND reparse=3`:                         1,
		`SELECT count(*) FROM files WHERE id='header' AND reparse=6`:                      1,
		`SELECT count(*) FROM meta WHERE key GLOB 'graph_token:*' AND value GLOB 'v59:*'`: 2,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:         1,
		`SELECT count(*) FROM module_reexports`:                                           0,
	})
}

func TestGoMethodMigration(t *testing.T) {
	checkGraphMigration(t, 61, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('go','/a','lib.go','go','h',1,1,1,2,0),
 ('old','/b','lib.go','go','h',1,1,1,0,3),
 ('older','/b','test.go','go','h',1,1,1,0,4),
 ('script','/a','lib.js','javascript','h',1,1,1,0,7),
 ('other','/c','lib.py','python','h',1,1,1,0,0);
 INSERT INTO meta VALUES('graph_token:/a','old'),('graph_token:/b','pending'),('graph_token:/c','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE id='go' AND go_package='' AND reparse=8 AND refresh_terms=2`:         1,
		`SELECT count(*) FROM files WHERE reparse=3 AND language='go'`:                                         2,
		`SELECT count(*) FROM files WHERE id='script' AND reparse=7`:                                           1,
		`SELECT count(*) FROM meta WHERE key GLOB 'graph_token:*' AND value GLOB 'v60:*'`:                      2,
		`SELECT count(*) FROM meta WHERE key='graph_token:/c' AND value='ok'`:                                  1,
		`SELECT count(*) FROM pragma_table_info('call_results') WHERE name IN ('result_index','result_count')`: 2,
	})
}

func TestWebBaseMigration(t *testing.T) {
	checkGraphMigration(t, 62, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('js','/a','main.js','javascript','h',1,1,1,0,7),
 ('tsx','/a','ui.tsx','tsx','h',1,1,1,2,3),
 ('plain','/a','api.ts','typescript','h',1,1,1,0,7),
 ('embedded','/b','app.vue','vue','h',1,1,1,0,0),
 ('other','/c','core.py','python','h',1,1,1,0,0);
 INSERT INTO edges(id,kind,file_id,line) VALUES
 ('1','extends','js',1),('2','implements','tsx',1),('3','calls','plain',1),
 ('4','extends','embedded',2),('5','extends','other',2);
 INSERT INTO meta VALUES('graph_token:/a','old'),('graph_token:/b','previous'),('graph_token:/c','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE id='embedded' AND reparse=9`:                    1,
		`SELECT count(*) FROM files WHERE id='js' AND reparse=7`:                          1,
		`SELECT count(*) FROM files WHERE id='tsx' AND reparse=3 AND refresh_terms=2`:     1,
		`SELECT count(*) FROM files WHERE id='plain' AND reparse=7`:                       1,
		`SELECT count(*) FROM files WHERE id='other' AND reparse=0`:                       1,
		`SELECT count(*) FROM meta WHERE key GLOB 'graph_token:*' AND value GLOB 'v61:*'`: 2,
		`SELECT count(*) FROM meta WHERE key='graph_token:/c' AND value='ok'`:             1,
	})
}

func TestRustSelfMigrationOnlyRevisitsCompetingCalls(t *testing.T) {
	checkGraphMigration(t, 63, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('a','/lib','lib.rs','rust','h',1,1,1,2,0), ('b','/lib','build.rs','rust','h',1,1,1,0,0),
 ('one','/app','one.rs','rust','h',1,1,1,0,0), ('other','/app','other.rs','rust','h',1,1,1,0,0),
 ('py','/app','lib.py','python','h',1,1,1,0,0), ('older','/app','old.rs','rust','h',1,1,1,0,1);
 INSERT INTO nodes(id, file_id,kind,name,start_byte,end_byte,start_line,end_line)
 VALUES ('x','a','method','run',0,10,1,1),('y','b','method','run',0,10,1,1);
 INSERT INTO edges(id,file_id,kind,dst_recv,line)
 SELECT id,id,'calls',CASE id WHEN 'b' THEN 'Self' WHEN 'other' THEN 'x' ELSE 'self' END,1 FROM files;
 INSERT INTO edge_candidates(edge_id,dst_node_id,method)
 SELECT e.id,n.id,'typed' FROM edges e CROSS JOIN nodes n WHERE e.id<>'one' OR n.id='x';
 INSERT INTO meta VALUES('graph_token:/lib','current'),('graph_token:/app','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE reparse=5 AND id IN ('a','b')`:                 2,
		`SELECT count(*) FROM files WHERE reparse=0`:                                     3,
		`SELECT count(*) FROM files WHERE id='older' AND reparse=1`:                      1,
		`SELECT count(*) FROM files WHERE id='a' AND refresh_terms=2`:                    1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v62:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/app' AND value='ok'`:          1,
	})
}

func TestPythonOrderMigration(t *testing.T) {
	checkGraphMigration(t, 64, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('a','/lib','views.py','python','h',1,1,1,2,0), ('pending','/lib','other.py','python','h',1,1,1,0,3),
 ('one','/app','one.py','python','h',1,1,1,0,0), ('notpy','/app','other.rs','rust','h',1,1,1,0,0);
 INSERT INTO nodes(id, file_id,kind,name,start_byte,end_byte,start_line,end_line)
 SELECT id,id,'class','View',0,10,1,1 FROM files;
 INSERT INTO nodes(id, file_id,kind,name,start_byte,end_byte,start_line,end_line)
 VALUES ('second','one','class','Other',12,20,2,2);
 INSERT INTO edges(id,file_id,src_node_id,kind,line,dst_name)
 SELECT id,id,id,'extends',1,'First' FROM files;
 INSERT INTO edges(id,file_id,src_node_id,kind,line,dst_name)
 SELECT id||'b',id,CASE id WHEN 'one' THEN 'second' ELSE id END,'extends',1,'Second' FROM files;
 INSERT INTO meta VALUES('graph_token:/lib','current'),('graph_token:/app','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE reparse=10 AND id='a' AND refresh_terms=2`:     1,
		`SELECT count(*) FROM files WHERE reparse=0`:                                     2,
		`SELECT count(*) FROM files WHERE id='pending' AND reparse=3`:                    1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v63:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/app' AND value='ok'`:          1,
	})
}

func TestPythonTypesMigration(t *testing.T) {
	checkGraphMigration(t, 65, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('provider','/lib','cache.py','python','h',1,1,1,2,10),
 ('reader','/lib','read.py','python','h',1,1,1,0,0),
 ('alias','/lib','use.py','python','h',1,1,1,0,0),
 ('pending','/lib','old.py','python','h',1,1,1,0,3),
 ('plain','/other','app.py','python','h',1,1,1,0,0),
 ('other','/other','app.ts','typescript','h',1,1,1,0,0);
 INSERT INTO nodes(id,file_id,kind,name,start_byte,end_byte,start_line,end_line)
 SELECT id,id,'class','Store',0,10,1,1 FROM files WHERE id IN ('provider','other');
 INSERT INTO edges(id,file_id,kind,line,dst_name) VALUES
 ('i','reader','imports',1,'Store'),('a','alias','calls',1,'Client');
 INSERT INTO module_calls(edge_id,specifier,name) VALUES ('a','/python.cache','Store');
 INSERT INTO type_bindings(id,file_id,name,type_name,scope_start_byte,scope_end_byte)
 SELECT id,id,'client','Store',0,20 FROM files WHERE id IN ('reader','plain');
 INSERT INTO meta VALUES('graph_token:/lib','current'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE reparse=3 AND id IN ('provider','reader','alias','pending')`: 4,
		`SELECT count(*) FROM files WHERE reparse=0 AND worktree='/other'`:                             2,
		`SELECT count(*) FROM files WHERE refresh_terms=2 AND id='provider'`:                           1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v64:current'`:               1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:                      1,
	})
}

func TestMigrationV66QueuesJavaOnly(t *testing.T) {
	checkGraphMigration(t, 66, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('j','/lib','Task.java','java','h',1,1,1,2,0),
 ('k','/lib','Call.kt','kotlin','h',1,1,1,0,0),
 ('s','/other','Task.scala','scala','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE id='j' AND reparse=1 AND refresh_terms=2`:      1,
		`SELECT count(*) FROM files WHERE reparse=0`:                                     2,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v65:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
	})
}

func TestMigrationV67RefreshesExistingJavaCalls(t *testing.T) {
	checkGraphMigration(t, 67, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('old','/lib','Task.java','java','h',1,1,1,0,0),
 ('new','/pending','Call.java','java','h',1,1,1,0,1),
 ('kt','/other','Task.kt','kotlin','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/pending','v65:prior'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE language='java' AND reparse=1`:                   2,
		`SELECT count(*) FROM files WHERE reparse=0`:                                       1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v66:current'`:   1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/pending' AND value='v65:prior'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:          1,
		`SELECT count(*) FROM java_arguments`:                                              0,
	})
}

func TestMigrationV68ChecksTemplateSources(t *testing.T) {
	checkGraphMigration(t, 68, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('header','/lib','src/defs.h','c','h',1,1,1,2,0),
 ('old','/old','old.hpp','cpp','h',1,1,1,0,2),
 ('cpp','/cpp','box.cpp','cpp','h',1,1,1,0,0),
 ('objc','/other','main.h','objc','h',1,1,1,0,0),
 ('c','/other','impl.c','c','h',1,1,1,0,0);
 INSERT INTO meta VALUES('graph_token:/lib','current'),('graph_token:/cpp','loaded'),
 ('graph_token:/other','ok'),('graph_token:/old','already');`, map[string]int{
		`SELECT count(*) FROM files WHERE id='header' AND reparse=6 AND refresh_terms=2`: 1,
		`SELECT count(*) FROM files WHERE id='old' AND reparse=2`:                        1,
		`SELECT count(*) FROM files WHERE id='cpp' AND reparse=6`:                        1,
		`SELECT count(*) FROM files WHERE worktree='/other' AND reparse=0`:               2,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v67:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/cpp' AND value='v67:loaded'`:  1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/old' AND value='already'`:     1,
	})
}

func TestMigrationV69RefreshesOnlyCSharpCalls(t *testing.T) {
	checkGraphMigration(t, 69, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('old','/lib','Writer.cs','csharp','h',1,1,1,0,0),
 ('new','/pending','Call.csx','csharp','h',1,1,1,1,1),
 ('java','/other','Task.java','java','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/pending','already'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE language='csharp' AND reparse=1`:               2,
		`SELECT count(*) FROM files WHERE id='new' AND refresh_terms=1`:                  1,
		`SELECT count(*) FROM files WHERE id='java' AND reparse=0`:                       1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v68:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/pending' AND value='already'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
	})
}

func TestMigrationV70RefreshesOnlyPHPReferences(t *testing.T) {
	checkGraphMigration(t, 70, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('old','/lib','Reader.php','php','h',1,1,1,0,0),
 ('new','/pending','page.phtml','php','h',1,1,1,1,1),
 ('script','/other','user.js','javascript','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/pending','already'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE language='php' AND reparse=1`:                  2,
		`SELECT count(*) FROM files WHERE id='new' AND refresh_terms=1`:                  1,
		`SELECT count(*) FROM files WHERE id='script' AND reparse=0`:                     1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v69:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/pending' AND value='already'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
	})
}

func TestMigrationV71RefreshesOnlyKotlinImports(t *testing.T) {
	checkKotlinMigration(t, 71, "v70:")
}

func TestMigrationV72RefreshesOnlyKotlinReceivers(t *testing.T) {
	checkKotlinMigration(t, 72, "v71:")
}

func TestMigrationV73RefreshesOnlyRubyClasses(t *testing.T) {
	checkGraphMigration(t, 73, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('ruby','/lib','reader.rb','ruby','h',1,1,1,0,0),
 ('pending','/pending','Rakefile','ruby','h',1,1,1,1,1),
 ('other','/other','reader.py','python','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/pending','already'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE language='ruby' AND reparse=1`:                 2,
		`SELECT count(*) FROM files WHERE id='pending' AND refresh_terms=1`:              1,
		`SELECT count(*) FROM files WHERE id='other' AND reparse=0`:                      1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v72:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/pending' AND value='already'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
	})
}

func TestMigrationV74RefreshesOnlyJavaArrays(t *testing.T) {
	checkGraphMigration(t, 74, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('java','/lib','Reader.java','java','h',1,1,1,0,0),
 ('pending','/pending','Main.java','java','h',1,1,1,1,1),
 ('other','/other','Reader.kt','kotlin','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/pending','already'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE language='java' AND reparse=1`:                 2,
		`SELECT count(*) FROM files WHERE id='pending' AND refresh_terms=1`:              1,
		`SELECT count(*) FROM files WHERE id='other' AND reparse=0`:                      1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v73:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/pending' AND value='already'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
	})
}

func TestMigrationV75KeepsFileHashesAndTokens(t *testing.T) {
	checkGraphMigration(t, 75, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('f','/lib','reader.go','go','original',42,17,1,1,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current');`, map[string]int{
		`SELECT count(*) FROM files WHERE id='f' AND content_hash='original' AND mtime=42 AND size=17 AND inode=0 AND ctime_ns=0`: 1,
		`SELECT count(*) FROM files WHERE id='f' AND refresh_terms=1 AND reparse=0`:                                               1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='current'`:                                              1,
	})
}

func TestMigrationV76RefreshesOnlyCpp(t *testing.T) {
	checkGraphMigration(t, 76, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('header','/lib','reader.h','cpp','h',1,1,1,0,0),
 ('pending','/pending','main.cpp','cpp','h',1,1,1,1,6),
 ('c','/other','reader.h','c','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/pending','already'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE language='cpp' AND reparse=1`:                  2,
		`SELECT count(*) FROM files WHERE id='pending' AND refresh_terms=1`:              1,
		`SELECT count(*) FROM files WHERE id='c' AND reparse=0`:                          1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='v75:current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/pending' AND value='already'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:        1,
	})
}

func checkKotlinMigration(t *testing.T, version int, prefix string) {
	t.Helper()
	checkGraphMigration(t, version, `INSERT INTO files(id,worktree,path,language,content_hash,mtime,size,last_indexed_at,refresh_terms,reparse) VALUES
 ('old','/lib','Reader.kt','kotlin','h',1,1,1,0,0),
 ('new','/pending','build.kts','kotlin','h',1,1,1,1,1),
 ('java','/other','Main.java','java','h',1,1,1,0,0);
 INSERT INTO meta VALUES ('graph_token:/lib','current'),('graph_token:/pending','already'),('graph_token:/other','ok');`, map[string]int{
		`SELECT count(*) FROM files WHERE language='kotlin' AND reparse=1`:                         2,
		`SELECT count(*) FROM files WHERE id='new' AND refresh_terms=1`:                            1,
		`SELECT count(*) FROM files WHERE id='java' AND reparse=0`:                                 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/lib' AND value='` + prefix + `current'`: 1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/pending' AND value='already'`:           1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/other' AND value='ok'`:                  1,
	})
}

func TestMigrationV77RechecksCheckoutAfterUndo(t *testing.T) {
	checkGraphMigration(t, 77, `INSERT INTO meta(key,value) VALUES
 ('graph_token:/one','clean'),('graph_token:/two','other'),('graph_token:/none',''),
 ('graph_tokenized','unrelated'),('graph_resolve_pending:/one','1');`, map[string]int{
		`SELECT count(*) FROM meta WHERE key='graph_token:/one' AND value='v76:clean'`:   1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/two' AND value='v76:other'`:   1,
		`SELECT count(*) FROM meta WHERE key='graph_token:/none' AND value=''`:           1,
		`SELECT count(*) FROM meta WHERE key='graph_tokenized' AND value='unrelated'`:    1,
		`SELECT count(*) FROM meta WHERE key='graph_resolve_pending:/one' AND value='1'`: 1,
	})
}
