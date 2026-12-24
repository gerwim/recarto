package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

func TestIndexBatchCheckpoint(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	st.DB.SetMaxOpenConns(1) // inspect the exact connection the batch used

	var pageSize int
	if err := st.DB.QueryRow("PRAGMA page_size").Scan(&pageSize); err != nil {
		t.Fatal(err)
	}
	if _, err := st.DB.Exec("PRAGMA wal_autocheckpoint=137"); err != nil {
		t.Fatal(err)
	}
	check := func(c Conn, want int) {
		t.Helper()
		for name, value := range map[string]int{"wal_autocheckpoint": want, "synchronous": 1, "foreign_keys": 1} {
			var got int
			if err := c.QueryRowContext(t.Context(), "PRAGMA "+name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != value {
				t.Errorf("%s = %d, want %d", name, got, value)
			}
		}
	}
	for _, wantErr := range []error{nil, context.Canceled} {
		ctx, cancel := context.WithCancel(t.Context())
		err := st.WriteTxIndex(ctx, func(c Conn) error {
			check(c, (64<<20)/pageSize)
			if wantErr != nil {
				cancel()
			}
			return ctx.Err()
		})
		cancel()
		if !errors.Is(err, wantErr) {
			t.Fatalf("batch error = %v, want %v", err, wantErr)
		}
		if err := st.WriteTx(t.Context(), func(c Conn) error {
			check(c, 137)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
