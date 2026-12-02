package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/gerwim/recarto/internal/clock"
	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
	"github.com/gerwim/recarto/internal/syncwire"
)

func TestRecordMemorySupersedesAliasUnionShortIDAndRefs(t *testing.T) {
	ctx := context.Background()
	a := newTestApp(t, "main")

	idA, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "A", Body: "First learning alpha for MCP consolidation",
		Refs:   []memory.Ref{{Type: memory.RefFile, Value: "a.go"}},
		Branch: "main", Pinned: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	idB, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "B", Body: "Second learning beta for MCP consolidation",
		Refs:   []memory.Ref{{Type: memory.RefSymbol, Value: "Beta"}},
		Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	idC, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "C", Body: "Third learning gamma for single alias check",
		Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Single supersedes_id populates both superseded_id and superseded_ids.
	outSingle, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind:         "learning",
		Title:        "C2",
		Body:         "Replaces C via single supersedes_id alias",
		SupersedesID: ids.Short(idC),
	})
	if err != nil {
		t.Fatal(err)
	}
	if outSingle.Superseded != idC || len(outSingle.SupersededIDs) != 1 || outSingle.SupersededIDs[0] != idC {
		t.Fatalf("single alias output = %+v, want superseded_id=%s and superseded_ids=[%s]", outSingle, idC, idC)
	}

	// Empty entry in supersedes_ids is rejected.
	if _, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind:          "learning",
		Body:          "invalid empty target",
		SupersedesIDs: []string{idA, "  "},
	}); err == nil {
		t.Fatal("expected error for blank entry in supersedes_ids")
	}

	// Union + dedup supersedes_id (short) + supersedes_ids (full + short) with omitted refs.
	outMulti, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind:          "learning",
		Title:         "A+B",
		Body:          "Consolidated learning combining alpha and beta",
		SupersedesID:  "[" + ids.Short(idA) + "]",
		SupersedesIDs: []string{idA, ids.Short(idB)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if outMulti.Superseded != "" {
		t.Fatalf("expected Superseded omitted when >1 superseded, got %q", outMulti.Superseded)
	}
	if len(outMulti.SupersededIDs) != 2 || outMulti.SupersededIDs[0] != idA || outMulti.SupersededIDs[1] != idB {
		t.Fatalf("SupersededIDs = %v, want [%s %s]", outMulti.SupersededIDs, idA, idB)
	}
	rec, err := a.Engine.GetByID(ctx, outMulti.ID)
	if err != nil || rec == nil {
		t.Fatalf("GetByID = %v, %v", rec, err)
	}
	if !rec.Pinned || len(rec.Refs) != 2 {
		t.Fatalf("expected inherited Pinned=true and 2 refs, got pinned=%v refs=%+v", rec.Pinned, rec.Refs)
	}

	// Ambiguous short ID in supersedes_ids must fail before writing.
	amb1 := "01a11111-1111-1111-1111-111111111111"
	amb2 := "01a11111-2222-2222-2222-222222222222"
	for _, aid := range []string{amb1, amb2} {
		if _, _, err := a.Engine.SyncApply(ctx, syncwire.Record{
			ID: aid, Kind: "learning", Title: aid, Body: "ambiguous " + aid,
			CreatedAt: 1, UpdatedAt: 1, Status: "active",
		}); err != nil {
			t.Fatal(err)
		}
	}
	_, err = recordMemory(ctx, a, RecordMemoryInput{
		Kind:          "learning",
		Body:          "Should reject ambiguous short id",
		SupersedesIDs: []string{"01a11111"},
	})
	var ambErr *memory.AmbiguousIDError
	if !errors.As(err, &ambErr) {
		t.Fatalf("expected AmbiguousIDError, got %v", err)
	}
}

func TestRouteMultiSupersedesCodeless(t *testing.T) {
	ctx := context.Background()
	clk := clock.NewFake(time.UnixMilli(5_000_000))
	folder, recarto, second := routeRepos(t)
	a := codelessApp(t, folder, clk, recarto, second)

	r1, _, _, err := a.Repos[0].Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "R1", Body: "Recarto decision one",
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "README.md"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	r2, _, _, err := a.Repos[0].Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "R2", Body: "Recarto decision two",
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "go.mod"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	s1, _, _, err := a.Repos[1].Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "S1", Body: "Second repo decision one", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	w1, _, _, err := a.Workspace.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "W1", Body: "Workspace decision one",
	})
	if err != nil {
		t.Fatal(err)
	}
	w2, _, _, err := a.Workspace.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "W2", Body: "Workspace decision two",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Spanning two served repos: refused atomically naming both stores.
	before := totalMemoryRows(t, a)
	_, err = recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Body: "Cross-repo should fail", SupersedesIDs: []string{r1, s1},
	})
	if err == nil || !strings.Contains(err.Error(), "recarto") || !strings.Contains(err.Error(), "second") {
		t.Fatalf("cross-repo refusal = %v", err)
	}
	if totalMemoryRows(t, a) != before {
		t.Fatal("cross-repo refusal modified stores")
	}

	// 2. Spanning repo + workspace: refused atomically naming both.
	_, err = recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Body: "Repo+workspace should fail", SupersedesIDs: []string{r1, w1},
	})
	if err == nil || !strings.Contains(err.Error(), "recarto") || !strings.Contains(err.Error(), "workspace store") {
		t.Fatalf("repo+workspace refusal = %v", err)
	}
	if totalMemoryRows(t, a) != before {
		t.Fatal("repo+workspace refusal modified stores")
	}

	// 3. One valid + one missing ID: refused atomically naming recarto and not found.
	_, err = recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Body: "Missing target should fail", SupersedesIDs: []string{r1, "missing-xyz"},
	})
	if err == nil || !strings.Contains(err.Error(), "recarto") || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing target refusal = %v", err)
	}
	if totalMemoryRows(t, a) != before {
		t.Fatal("missing target refusal modified stores")
	}

	// 4. All targets in workspace without scope=workspace: refused naming workspace store.
	_, err = recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Body: "Workspace targets without scope", SupersedesIDs: []string{w1, w2},
	})
	if err == nil || !strings.Contains(err.Error(), "workspace store") {
		t.Fatalf("workspace-only refusal = %v", err)
	}
	if totalMemoryRows(t, a) != before {
		t.Fatal("workspace-only refusal modified stores")
	}

	// 5. TOCTOU race: delete r2 between routing and write -> ErrNotHeld -> rolled back.
	beforeRoutedWrite = func() {
		beforeRoutedWrite = nil
		_ = a.Repos[0].Store.WriteTx(ctx, func(c store.Conn) error {
			_, err := c.ExecContext(ctx, `DELETE FROM memories WHERE id=?`, r2)
			return err
		})
	}
	t.Cleanup(func() { beforeRoutedWrite = nil })
	_, err = recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Body: "TOCTOU race", SupersedesIDs: []string{r1, r2},
	})
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("TOCTOU refusal = %v", err)
	}
	recR1, _ := a.Repos[0].Engine.GetByID(ctx, r1)
	if recR1.Status != "active" {
		t.Fatalf("r1 status = %q after TOCTOU rollback, want active", recR1.Status)
	}

	// 6. Both targets in recarto: routes cleanly, supersedes both, inherits unioned refs.
	r3, _, _, err := a.Repos[0].Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "R3", Body: "Recarto decision three",
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "go.mod"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Title: "R1+R3", Body: "Consolidated recarto decisions",
		SupersedesIDs: []string{r1, r3},
	})
	if err != nil {
		t.Fatal(err)
	}
	if out.Repo != "recarto" || len(out.SupersededIDs) != 2 {
		t.Fatalf("routed consolidation output = %+v", out)
	}
	recCons, _ := a.Repos[0].Engine.GetByID(ctx, out.ID)
	if len(recCons.Refs) != 2 {
		t.Fatalf("expected 2 inherited refs in routed mode, got %+v", recCons.Refs)
	}
}

func TestRecordMemoryNonRoutedRejectsUnresolvedSupersedes(t *testing.T) {
	a := newTestApp(t, "main")
	ctx := context.Background()

	validID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "valid", Body: "valid memory body", Branch: a.Git.Branch,
	})
	if err != nil {
		t.Fatal(err)
	}

	if _, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "learning", Body: "replacement one", SupersedesID: "[deadbeef]",
	}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found error for unresolved supersedes_id, got %v", err)
	}

	if _, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "learning", Body: "replacement two", SupersedesIDs: []string{validID, "[deadbeef]"},
	}); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("expected not-found error for unresolved supersedes_ids entry, got %v", err)
	}

	got, _ := a.Engine.GetByID(ctx, validID)
	if got == nil || got.Status != "active" {
		t.Fatalf("valid target mutated on rejected write: %+v", got)
	}
	var count int
	if err := a.Store.DB.QueryRow(`SELECT COUNT(*) FROM memories`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("memories count = %d, err=%v; want 1", count, err)
	}
}
