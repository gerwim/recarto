package storetest

import (
	"database/sql"
	"io"
	"testing"
)

// Close reports cleanup failures on a database, test fixture or cursor.
// A cursor can end early without a Scan error, so check iteration too.
func Close(t testing.TB, resource io.Closer) {
	t.Helper()
	if err := resource.Close(); err != nil {
		t.Errorf("close %T: %v", resource, err)
		return
	}
	if rows, ok := resource.(*sql.Rows); ok {
		if err := rows.Err(); err != nil {
			t.Errorf("reading rows: %v", err)
		}
	}
}
