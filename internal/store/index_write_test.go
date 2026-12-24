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
	check := func(t *testing.T, c Conn, want, foreignKeys int) {
		t.Helper()
		for name, value := range map[string]int{"wal_autocheckpoint": want, "synchronous": 1, "foreign_keys": foreignKeys} {
			var got int
			if err := c.QueryRowContext(t.Context(), "PRAGMA "+name).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != value {
				t.Errorf("%s = %d, want %d", name, got, value)
			}
		}
	}
	for _, phase := range []struct {
		name        string
		write       func(context.Context, func(Conn) error) error
		foreignKeys int
	}{
		{"files", st.WriteTxIndex, 1},
		{"resolution", st.WriteTxBulk, 0},
	} {
		t.Run(phase.name, func(t *testing.T) {
			for _, wantErr := range []error{nil, context.Canceled} {
				ctx, cancel := context.WithCancel(t.Context())
				err := phase.write(ctx, func(c Conn) error {
					check(t, c, (64<<20)/pageSize, phase.foreignKeys)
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
					check(t, c, 137, 1)
					return nil
				}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
