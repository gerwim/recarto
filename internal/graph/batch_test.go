package graph

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/store"
)

// TestReconcileIndexesManyFilesAcrossBatchBoundary guards the batched-write path:
// indexing more files than one write batch holds must still persist every file
// and symbol (no file dropped at a batch boundary).
func TestReconcileIndexesManyFilesAcrossBatchBoundary(t *testing.T) {
	e := newTestEngine(t)
	ctx := context.Background()
	wt := t.TempDir()

	const n = indexBatchSize*2 + 5 // span several full batches plus a partial tail
	for i := 0; i < n; i++ {
		writeFile(t, wt, fmt.Sprintf("f%03d.go", i),
			fmt.Sprintf("package p\nfunc F%03d(){}", i))
	}

	src := FSSource{Root: wt}
	if err := e.Reconcile(ctx, wt, src); err != nil {
		t.Fatal(err)
	}
	if got := countRows(t, e, "files", wt); got != n {
		t.Errorf("files = %d, want %d", got, n)
	}
	if got := countRows(t, e, "nodes", wt); got != n { // one func per file
		t.Errorf("nodes = %d, want %d", got, n)
	}
}

// A writer may roll back after reserving IDs or be retried on SQLITE_BUSY.
// The next writer sees the last committed range, even from a second pool.
func TestGraphIDReservationIsTransactional(t *testing.T) {
	e := newTestEngine(t)
	other, err := store.Open(e.st.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })

	ctx := t.Context()
	abort := errors.New("abort after reservation")
	reserve := func(db *store.Store, count int64, result error) string {
		t.Helper()
		var id string
		err := db.WriteTx(ctx, func(c store.Conn) error {
			st, err := prepareWriteStmts(ctx, c, count)
			if err != nil {
				return err
			}
			defer st.Close()
			id = st.nextID()
			return result
		})
		if !errors.Is(err, result) {
			t.Fatalf("reserve: %v, want %v", err, result)
		}
		return id
	}
	if got := reserve(e.st, 10, nil); got != "1" {
		t.Fatalf("first ID = %q", got)
	}
	if got := reserve(other, 25, abort); got != "11" {
		t.Fatalf("second pool got ID %q", got)
	}
	if got := reserve(e.st, 2, nil); got != "11" {
		t.Fatalf("failed transaction consumed IDs, got %q", got)
	}
}

func TestGraphIDsCoverAllRowsAcrossBatches(t *testing.T) {
	e := newTestEngine(t)
	files := map[string]string{}
	for i := range indexBatchSize + 2 {
		files[fmt.Sprintf("f%d.cs", i)] = fmt.Sprintf("class T%d { void Run(T%d t) { t.Run(t); } }", i, i)
	}
	if err := e.Reconcile(t.Context(), "/a", memSource{files: files}); err != nil {
		t.Fatal(err)
	}
	src := []byte("package q\nfunc F(){ G() }")
	if err := e.IndexFile(t.Context(), "/b", "b.go", src, 1, int64(len(src))); err != nil {
		t.Fatal(err)
	}
	var total, distinct, last, reserved, contains, bindings int
	err := e.st.DB.QueryRow(`
		WITH written(id) AS (
			SELECT id FROM files UNION ALL SELECT id FROM edges UNION ALL SELECT id FROM type_bindings
		)
		SELECT count(*), count(DISTINCT id), max(CAST(id AS INTEGER)),
		       (SELECT value FROM meta WHERE key='graph_next_id'),
		       (SELECT count(*) FROM edges WHERE kind='contains'), (SELECT count(*) FROM type_bindings)
		FROM written`).Scan(&total, &distinct, &last, &reserved, &contains, &bindings)
	if err != nil {
		t.Fatal(err)
	}
	if contains == 0 || bindings == 0 {
		t.Fatalf("incomplete fixture: %d containment edges, %d bindings", contains, bindings)
	}
	if total != distinct || total != last || total != reserved {
		t.Fatalf("rows=%d distinct=%d max=%d reserved=%d", total, distinct, last, reserved)
	}
}

type duplicateListing struct{ memSource }

func (s duplicateListing) List() ([]FileEntry, error) {
	files, err := s.memSource.List()
	return append(files, files...), err
}

func TestBatchRollsBackSourcesFilesAndGraphsTogether(t *testing.T) {
	e := newTestEngine(t)
	ctx := t.Context()
	wt := t.TempDir()
	src := duplicateListing{memSource{files: map[string]string{
		"a.go": "package p\nfunc Retained() {}\nfunc Former() {}\n",
	}}}
	if err := e.Reconcile(ctx, wt, src); err != nil {
		t.Fatal(err)
	}
	var id string
	if err := e.st.DB.QueryRow("SELECT id FROM nodes WHERE name='Retained'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	check := func(files, deltas, calls int, names map[string]string) {
		t.Helper()
		for q, want := range map[string]int{
			"SELECT count(*) FROM files":          files,
			"SELECT count(*) FROM source_fts":     files,
			"SELECT count(*) FROM semantic_files": files,
			"SELECT count(*) FROM nodes":          len(names) + 1,
			"SELECT count(*) FROM nodes_fts":      len(names) + 1,
			"SELECT count(*) FROM graph_deltas":   deltas,
			"SELECT count(*) FROM module_calls":   calls,
		} {
			var got int
			if err := e.st.DB.QueryRow(q).Scan(&got); err != nil || got != want {
				t.Errorf("%s = %d, %v, want %d", q, got, err, want)
			}
		}
		var current string
		if err := e.st.DB.QueryRow("SELECT id FROM nodes WHERE name='Retained'").Scan(&current); err != nil || current != id {
			t.Errorf("retained id = %q, %v, want %q", current, err, id)
		}
		for name, path := range names {
			for q, arg := range map[string]string{
				`SELECT files.path FROM source_fts JOIN files ON files.source_rowid=source_fts.rowid
				   WHERE source_fts MATCH ?`: sourceWordQuery(name),
				`SELECT f.path FROM nodes_fts JOIN node_fts_rows m ON nodes_fts.rowid=m.fts_rowid
				   JOIN nodes n ON n.id=m.node_id JOIN files f ON f.id=n.file_id
				   WHERE nodes_fts MATCH ?`: "name:" + name,
			} {
				var got string
				if err := e.st.DB.QueryRow(q, arg).Scan(&got); err != nil || got != path {
					t.Errorf("%s [%s]: %q, %v, want %q", q, name, got, err, path)
				}
			}
		}
	}
	src.files["a.go"] = "package p\nfunc Retained() {}\nfunc Replacement() {}\n"
	src.files["b.go"] = "package p\nfunc Addition() { Retained() }\n"
	// Force failures in both the declaration and relationship passes.
	for _, target := range []string{"nodes WHEN new.name='Addition'", "module_calls WHEN new.name='Retained'"} {
		if _, err := e.st.DB.Exec(`CREATE TRIGGER stop_batch BEFORE INSERT ON ` + target + `
			BEGIN SELECT RAISE(ABORT,'stop graph insert'); END`); err != nil {
			t.Fatal(err)
		}
		if err := e.Reconcile(ctx, wt, src); err == nil || !strings.Contains(err.Error(), "stop graph insert") {
			t.Fatalf("batch error on %s = %v", target, err)
		}
		check(1, 0, 0, map[string]string{"former": "a.go"})
		if _, err := e.st.DB.Exec("DROP TRIGGER stop_batch"); err != nil {
			t.Fatal(err)
		}
	}
	if err := e.Reconcile(ctx, wt, src); err != nil {
		t.Fatal(err)
	}
	check(2, 2, 1, map[string]string{"replacement": "a.go", "addition": "b.go"})
}
