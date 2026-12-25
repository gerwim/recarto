package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestReadRowsClosesEarlyAndReportsIterationFailures(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := st.Close(); err != nil {
			t.Error(err)
		}
	}()
	st.DB.SetMaxOpenConns(1)
	ctx := t.Context()
	stop := errors.New("stop reading")
	err = ReadRows(ctx, st.DB, "SELECT ? UNION ALL SELECT ?", func(rows *sql.Rows) error {
		if !rows.Next() {
			t.Fatal("no row")
		}
		return stop
	}, 1, 2)
	if !errors.Is(err, stop) || st.DB.Stats().InUse != 0 {
		t.Fatalf("early return: err=%v, in use=%d", err, st.DB.Stats().InUse)
	}
	// The first row succeeds. SQLite evaluates the failing expression
	// only when stepping to the second row.
	seen := 0
	err = ReadRows(ctx, st.DB, `SELECT 1 UNION ALL SELECT abs(-9223372036854775808)`, func(rows *sql.Rows) error {
		for rows.Next() {
			seen++
		}
		return nil
	})
	if err == nil || seen != 1 || st.DB.Stats().InUse != 0 {
		t.Fatalf("iteration error: rows=%d, err=%v, in use=%d", seen, err, st.DB.Stats().InUse)
	}
}
