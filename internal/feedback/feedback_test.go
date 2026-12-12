package feedback

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/memory"
)

func TestOpenIsRepoIndependentAndPersists(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("RECARTO_CACHE_DIR", dir)
	ctx := context.Background()

	b, err := Open(clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	// The store lives at the reserved id under the cache dir, regardless of cwd.
	want := filepath.Join(dir, StoreID, "store.db")
	if b.Store.Path() != want {
		t.Fatalf("store path = %q, want %q", b.Store.Path(), want)
	}
	if _, _, _, err := b.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindFeedback, Title: "t", Body: "b", Source: "test",
	}); err != nil {
		t.Fatal(err)
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen: the report persists in the same global store.
	b2, err := Open(clock.Real{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := b2.Close(); err != nil {
			t.Error(err)
		}
	}()
	recs, err := b2.Engine.List(ctx, memory.ListFilter{Kind: memory.KindFeedback})
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 {
		t.Fatalf("feedback records = %d, want 1", len(recs))
	}
}

func TestSortReports(t *testing.T) {
	recs := []*memory.Record{
		{ID: "id-b", ReinforcementCount: 1, UpdatedAt: 200},
		{ID: "id-a", ReinforcementCount: 1, UpdatedAt: 200},
		{ID: "id-old-high", ReinforcementCount: 3, UpdatedAt: 100},
		{ID: "id-newer", ReinforcementCount: 1, UpdatedAt: 300},
	}
	SortReports(recs)
	got := []string{recs[0].ID, recs[1].ID, recs[2].ID, recs[3].ID}
	want := []string{"id-old-high", "id-newer", "id-a", "id-b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SortReports order = %v, want %v", got, want)
	}
}

func TestSourceRepos(t *testing.T) {
	empty := SourceRepos(&memory.Record{})
	if empty == nil || len(empty) != 0 {
		t.Fatalf("SourceRepos(empty) = %#v, want non-nil empty slice", empty)
	}

	r := &memory.Record{
		Refs: []memory.Ref{
			{Type: memory.RefTag, Value: "repo:zeta"},
			{Type: memory.RefTag, Value: "other:ignored"},
			{Type: memory.RefFile, Value: "repo:not-a-tag"},
			{Type: memory.RefTag, Value: "repo:alpha"},
			{Type: memory.RefTag, Value: "repo:zeta"},
			{Type: memory.RefTag, Value: "repo:   "},
		},
	}
	got := SourceRepos(r)
	want := []string{"alpha", "zeta"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("SourceRepos = %v, want %v", got, want)
	}
}

func TestReportDetail(t *testing.T) {
	withExtra := &memory.Record{
		Title: "T",
		Body:  "T\n\nbody detail",
		Extra: map[string]any{"detail": "explicit detail"},
	}
	if got := ReportDetail(withExtra); got != "explicit detail" {
		t.Fatalf("ReportDetail(extra) = %q, want %q", got, "explicit detail")
	}

	fallback := &memory.Record{
		Title: "Crash on parse",
		Body:  "Crash on parse\n\nFull description here.",
	}
	if got := ReportDetail(fallback); got != "Full description here." {
		t.Fatalf("ReportDetail(fallback) = %q, want %q", got, "Full description here.")
	}

	noPrefix := &memory.Record{
		Title: "Title",
		Body:  "Plain body without title prefix",
	}
	if got := ReportDetail(noPrefix); got != "Plain body without title prefix" {
		t.Fatalf("ReportDetail(noPrefix) = %q, want %q", got, "Plain body without title prefix")
	}
}
