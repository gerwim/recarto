package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/memory"
)

func TestForgetRemovesMemory(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()

	id, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "stray", Body: "recorded in error", Branch: a.Git.Branch, Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := Forget(ctx, a, &out, []string{id}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "forgotten") || !strings.Contains(out.String(), id) {
		t.Fatalf("forget output unexpected:\n%s", out.String())
	}

	// A second forget of the same id is a no-op and says so.
	var out2 bytes.Buffer
	if err := Forget(ctx, a, &out2, []string{id}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2.String(), "no memory") {
		t.Fatalf("re-forget of deleted id should report no memory:\n%s", out2.String())
	}
}

func TestForgetUnknownIDIsNoOp(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	var out bytes.Buffer
	if err := Forget(ctx, a, &out, []string{"019e0000-0000-7000-0000-000000000000"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no memory") {
		t.Fatalf("unknown id should report no memory:\n%s", out.String())
	}
}

func TestForgetRequiresID(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()
	if err := Forget(ctx, a, &bytes.Buffer{}, nil); err == nil {
		t.Fatal("forget with no id should error")
	}
}

func TestForgetShortIDAndAmbiguity(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()

	id, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "short forget", Body: "forget by suffix", Branch: a.Git.Branch, Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := Forget(ctx, a, &out, []string{"[" + ids.Short(id) + "]"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "forgotten "+id) {
		t.Fatalf("forget short id output = %q, want forgotten %s", out.String(), id)
	}

	amb1 := "019f2cd8-0001-7abf-90ea-b1feabcd1234"
	amb2 := "019f2cd8-0002-7abf-90ea-b1feabcd1234"
	for _, aid := range []string{amb1, amb2} {
		if _, err := a.Store.DB.ExecContext(ctx,
			`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
			 VALUES (?, 'learning', 'amb', 'amb body', 'cli', 'active', 1000, 1000)`, aid); err != nil {
			t.Fatal(err)
		}
	}
	var amb *memory.AmbiguousIDError
	err = Forget(ctx, a, &bytes.Buffer{}, []string{"abcd1234"})
	if !errors.As(err, &amb) || len(amb.Matches) != 2 {
		t.Fatalf("expected AmbiguousIDError, got %v", err)
	}
	for _, aid := range []string{amb1, amb2} {
		if r, _ := a.Engine.GetByID(ctx, aid); r == nil {
			t.Fatalf("ambiguous forget deleted %s", aid)
		}
	}
}
