package store

import (
	"context"
	"database/sql"
)

// ReadRows runs read on a query cursor, closes the cursor on every exit and
// propagates iteration or close errors. The callback owns Next and Scan, and
// may stop early. It must not retain rows or start another query on c.
func ReadRows(ctx context.Context, c Conn, query string, read func(*sql.Rows) error, args ...any) (err error) {
	rows, err := c.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := rows.Close(); err == nil {
			err = closeErr
		}
	}()
	if err := read(rows); err != nil {
		return err
	}
	return rows.Err()
}
