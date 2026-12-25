package store

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/gerwim/recarto/internal/store/storetest"
)

func TestStableRead(t *testing.T) {
	ctx := t.Context()
	file := filepath.Join(t.TempDir(), "store.db")
	st, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, st)
	other, err := Open(file)
	if err != nil {
		t.Fatal(err)
	}
	defer storetest.Close(t, other)
	st.DB.SetMaxOpenConns(2)
	skip := func() { t.Fatal("unavailable observer ran a search") }
	if !st.StableRead(ctx, func() {
		if st.StableRead(ctx, skip) {
			t.Fatal("nested observer")
		}
		if err := st.DB.PingContext(ctx); err != nil {
			t.Fatal(err)
		}
	}) {
		t.Fatal("missed stable read")
	}
	for _, writer := range []*Store{st, other} {
		if st.StableRead(ctx, func() {
			// The final rows are identical. A search between the commits
			// could still have observed the temporary value.
			for _, q := range []string{"INSERT INTO meta VALUES('during','temporary')", "DELETE FROM meta WHERE key='during'"} {
				if _, err := writer.DB.ExecContext(ctx, q); err != nil {
					t.Fatal(err)
				}
			}
		}) {
			t.Fatal("accepted a result spanning two commits")
		}
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	if st.StableRead(cancelCtx, cancel) {
		t.Fatal("accepted after cancellation")
	}
	if !st.StableRead(ctx, func() {}) {
		t.Fatal("observer did not release its slot")
	}
	st.DB.SetMaxOpenConns(1)
	if st.StableRead(ctx, skip) || st.DB.Stats().InUse != 0 {
		t.Fatal("observer reserved the only connection")
	}
}
