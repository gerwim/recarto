package snapshot

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ledger"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
)

func TestImportRejectsBrokenSnapshotAtomically(t *testing.T) {
	const good = `{"id":"keep","kind":"decision","body":"use transactions for related changes"}`
	for name, broken := range map[string]string{
		"syntax":     `{"id":`,
		"missing id": `{"kind":"bug","body":"something went wrong"}`,
		"kind":       `{"id":"next","kind":"unknown"}`,
		"ref":        `{"id":"next","kind":"learning","refs":[{"type":"unknown","value":"bad"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			eng := newEngine(t)
			ins, rein, skip, err := Import(ctx, eng, strings.NewReader(good+"\n\n"+broken+"\n"))
			if err == nil || !strings.Contains(err.Error(), "line 3") || ins+rein+skip != 0 {
				t.Errorf("got %d inserted, %d reinforced, %d skipped and %v, want rollback with line 3", ins, rein, skip, err)
			}
			if got, err := eng.List(ctx, memory.ListFilter{}); err != nil || len(got) != 0 {
				t.Errorf("partially imported %d records: %v", len(got), err)
			}
			if pushes, err := eng.PendingPush(ctx); err != nil || len(pushes) != 0 {
				t.Fatalf("queued %d pushes: %v", len(pushes), err)
			}
		})
	}
}

func BenchmarkSnapshotImport(b *testing.B) {
	const size = 512
	var data bytes.Buffer
	for i := range size {
		fmt.Fprintf(&data, `{"id":"n%d","kind":"learning","title":"Build %d","body":"module%d retries queue%d when worker%d times out","refs":[{"type":"file","value":"queue%d.go"}]}`+"\n", i, i, i, i, i, i)
	}
	importNotes := func(b *testing.B, eng *memory.Engine, inserted int) {
		b.Helper()
		n, _, skipped, err := Import(b.Context(), eng, bytes.NewReader(data.Bytes()))
		if err != nil || n != inserted || skipped != size-inserted {
			b.Fatalf("inserted %d skipped %d: %v", n, skipped, err)
		}
	}
	b.Run("insert", func(b *testing.B) {
		for b.Loop() {
			b.StopTimer()
			st, err := store.Open(b.TempDir() + "/store.db")
			if err != nil {
				b.Fatal(err)
			}
			eng := memory.New(st, ledger.New(st), clock.Real{})
			b.StartTimer()
			importNotes(b, eng, size)
			b.StopTimer()
			if err := st.Close(); err != nil {
				b.Fatal(err)
			}
			b.StartTimer()
		}
	})
	b.Run("replay", func(b *testing.B) {
		eng := newEngine(b)
		importNotes(b, eng, size)
		for b.Loop() {
			importNotes(b, eng, 0)
		}
	})
}

type changingSnapshot struct {
	*strings.Reader
	next string
}

func (r changingSnapshot) Seek(offset int64, whence int) (int64, error) {
	r.Reset(r.next)
	return r.Reader.Seek(offset, whence)
}

func TestSessionImportRechecksDigest(t *testing.T) {
	const before = `{"id":"a","kind":"learning","body":"plain text"}`
	const after = `{"id":"b","kind":"learning","body":"new content"}`
	r := changingSnapshot{strings.NewReader(before), after}
	eng := newEngine(t)
	ctx := t.Context()
	if n, err := syncFrom(ctx, eng, r); err == nil || n != 0 {
		t.Fatalf("snapshot changed, got %d and %v", n, err)
	}
	if got, err := eng.List(ctx, memory.ListFilter{}); err != nil || len(got) != 0 {
		t.Fatalf("partially imported %d records: %v", len(got), err)
	}
	if n, err := syncFrom(ctx, eng, strings.NewReader(before)); err != nil || n != 1 {
		t.Fatalf("unchanged first digest should retry, got %d and %v", n, err)
	}
}
