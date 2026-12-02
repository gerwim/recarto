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

func TestTodoListAndDone(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()

	id, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindTodo, Title: "write docs", Body: "write the docs", Branch: a.Git.Branch, Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}

	var list bytes.Buffer
	if err := Todo(ctx, a, &list, []string{"list"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(list.String(), "write docs") || !strings.Contains(list.String(), id) {
		t.Fatalf("todo list missing the open todo:\n%s", list.String())
	}

	var done bytes.Buffer
	if err := Todo(ctx, a, &done, []string{"done", id}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(done.String(), "done") {
		t.Fatalf("todo done output unexpected:\n%s", done.String())
	}

	var list2 bytes.Buffer
	if err := Todo(ctx, a, &list2, []string{"list"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(list2.String(), id) {
		t.Fatalf("completed todo still listed:\n%s", list2.String())
	}

	// Short ID resolution and ambiguity for todo done.
	id2, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindTodo, Title: "short todo", Body: "done by suffix", Branch: a.Git.Branch, Source: "cli",
	})
	if err != nil {
		t.Fatal(err)
	}
	done.Reset()
	if err := Todo(ctx, a, &done, []string{"done", ids.Short(id2)}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(done.String(), "done "+id2) {
		t.Fatalf("todo done short id output = %q, want done %s", done.String(), id2)
	}

	amb1 := "019f2cd8-0001-7abf-90ea-b1fe11223344"
	amb2 := "019f2cd8-0002-7abf-90ea-b1fe11223344"
	for _, aid := range []string{amb1, amb2} {
		if _, err := a.Store.DB.ExecContext(ctx,
			`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
			 VALUES (?, 'todo', 'amb', 'amb body', 'cli', 'active', 1000, 1000)`, aid); err != nil {
			t.Fatal(err)
		}
	}
	var amb *memory.AmbiguousIDError
	err = Todo(ctx, a, &bytes.Buffer{}, []string{"done", "[11223344]"})
	if !errors.As(err, &amb) || len(amb.Matches) != 2 {
		t.Fatalf("expected AmbiguousIDError, got %v", err)
	}
	for _, aid := range []string{amb1, amb2} {
		if r, _ := a.Engine.GetByID(ctx, aid); r == nil || r.Status != "active" {
			t.Fatalf("ambiguous todo done modified %s: %+v", aid, r)
		}
	}
}
