package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/store/storetest"
)

// On first use the driver's journal_mode(WAL) can hit SQLITE_BUSY while
// establishing the connection, before any migration statement runs.
func TestOpenRetriesContendedWALSetup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	writer, err := sql.Open("sqlite", sqliteURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, writer)
	tx, err := writer.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("CREATE TABLE pending (id INTEGER)"); err != nil {
		t.Fatal(err)
	}

	// Verify that this lock blocks the initial connection itself.
	probe, err := openPool(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, probe)
	if err := probe.Ping(); !IsBusy(err) {
		t.Fatalf("expected contention on WAL setup, got %v", err)
	}

	released := make(chan error, 1)
	time.AfterFunc(80*time.Millisecond, func() { released <- tx.Rollback() })
	st, err := open(path, 1)
	if releaseErr := <-released; releaseErr != nil {
		t.Fatal(releaseErr)
	}
	if err != nil {
		t.Fatalf("opening a new store after transient WAL contention: %v", err)
	}
	defer storetest.Close(t, st)
	var mode string
	if err := st.DB.QueryRow("PRAGMA journal_mode").Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal mode = %q, err = %v", mode, err)
	}
}

// TestMigrateCurrentSchemaSkipsWriteLock is the regression test for the
// read-path contention that produced intermittent "database is locked"
// (SQLITE_BUSY) on busy stores: Migrate runs on every Open — every CLI query,
// every hook, every MCP startup — but it used to BEGIN IMMEDIATE (acquire the
// single WAL writer lock) unconditionally, even when the schema was already
// current (the overwhelmingly common case). So a read-only open fired while any
// writer held the lock (a reconcile/index, or a second recarto process) competed
// for the writer and could hard-fail once the busy_timeout + retry budget was
// exhausted. With an already-current schema Migrate must instead read
// user_version lock-free (WAL permits a reader under a held writer) and return
// without ever needing the lock.
func TestMigrateCurrentSchemaSkipsWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	// Tiny busy_timeout: if Migrate wrongly tried to take the contended write
	// lock it would SQLITE_BUSY almost immediately rather than mask the bug by
	// waiting. Open already migrated the store to the latest version.
	st, err := open(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	ctx := context.Background()

	// Hold the single WAL writer lock for the duration from an independent
	// connection, simulating an in-flight reconcile/index or another process.
	blocker, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, blocker)
	bconn, err := blocker.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bconn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("blocker BEGIN IMMEDIATE: %v", err)
	}
	defer func() { _, _ = bconn.ExecContext(ctx, "ROLLBACK") }()

	// Schema is current, so Migrate must succeed via the lock-free fast path and
	// never touch the held write lock.
	if err := Migrate(st.DB); err != nil {
		t.Fatalf("Migrate on a current schema must not contend for the write lock, got: %v", err)
	}
}

// TestMigratePendingRetriesPastTransientBusy keeps coverage of the slow path:
// when a migration IS pending, Migrate must take the write lock — and retry past
// a transiently held one (busy_timeout per attempt + bounded backoff) rather than
// hard-failing with SQLITE_BUSY, so a concurrent reconcile cannot take down an
// upgrade.
func TestMigratePendingRetriesPastTransientBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.db")
	st, err := open(path, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	ctx := context.Background()

	// Roll the recorded version back one so the last migration is pending again.
	// Re-running it is idempotent (see TestLatestCheckMigrationPreservesMemoriesAndColumns),
	// so this exercises the lock + apply path without a bespoke migration.
	if _, err := st.DB.ExecContext(ctx,
		fmt.Sprintf("PRAGMA user_version = %d", schemaVersion-1)); err != nil {
		t.Fatal(err)
	}

	blocker, err := sql.Open("sqlite", "file:"+path+"?_pragma=busy_timeout(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, blocker)
	bconn, err := blocker.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bconn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("blocker BEGIN IMMEDIATE: %v", err)
	}

	// Release the lock after a short hold; Migrate must keep retrying until then.
	const hold = 120 * time.Millisecond
	go func() {
		time.Sleep(hold)
		_, _ = bconn.ExecContext(ctx, "COMMIT")
		_ = bconn.Close()
	}()

	start := time.Now()
	if err := Migrate(st.DB); err != nil {
		t.Fatalf("Migrate should retry past transient BUSY and apply the pending migration, got: %v", err)
	}
	if elapsed := time.Since(start); elapsed < hold-20*time.Millisecond {
		t.Fatalf("Migrate returned after %v; expected it to wait out the ~%v held lock", elapsed, hold)
	}
	var v int
	if err := st.DB.QueryRow("PRAGMA user_version").Scan(&v); err != nil {
		t.Fatal(err)
	}
	if v != schemaVersion {
		t.Fatalf("user_version = %d after migrate, want %d", v, schemaVersion)
	}
}

// Two binaries saw the same pending migration. Run the newer one between
// the older one's lock-free read and its acquisition of the writer lock.
func TestMigratePendingPreservesNewerVersion(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := openPool(path, 500)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, db)
	older, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, older)
	var version int
	if err := older.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 0 {
		t.Fatalf("initial version = %d, err = %v", version, err)
	}

	newer, err := openPool(path, 500)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, newer)
	steps := []migration{
		{sql: "CREATE TABLE notes (id INTEGER PRIMARY KEY)"},
		{sql: "ALTER TABLE notes ADD COLUMN body TEXT"},
	}
	if err := migrateOnce(ctx, newer, steps); err != nil {
		t.Fatal(err)
	}
	if err := migratePending(ctx, older, steps[:1], true); err != nil {
		t.Fatal(err)
	}
	if err := older.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil || version != 2 {
		t.Fatalf("version after older opener = %d, want 2, err = %v", version, err)
	}
	if err := migrateOnce(ctx, newer, steps); err != nil {
		t.Fatalf("reopened store replayed an applied migration: %v", err)
	}
}

func TestMigrateInvalidVersion(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, db)
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA user_version = -1"); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(db); err == nil {
		t.Fatal("accepted a negative migration index")
	}
	var version int
	if err := db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != -1 {
		t.Fatalf("version after failed migration = %d, err = %v", version, err)
	}
	if _, err := db.Exec("BEGIN IMMEDIATE; ROLLBACK"); err != nil {
		t.Fatalf("failed migration held the writer lock: %v", err)
	}
}
