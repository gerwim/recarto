package mcp

import (
	"context"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/gitctx"
	"github.com/gerwim/recarto/internal/memory"
)

func TestRateMemorySchema(t *testing.T) {
	sNoRepos := rateMemorySchema(app.Served{})
	if sNoRepos.Properties["repo"] != nil {
		t.Fatal("repo property must be omitted when sv.Repos is false")
	}
	sWithRepos := rateMemorySchema(app.Served{Repos: true})
	if sWithRepos.Properties["repo"] == nil {
		t.Fatal("repo property must be present when sv.Repos is true")
	}
	items := sNoRepos.Properties["items"]
	if items == nil || items.MinItems == nil || *items.MinItems != 1 || items.MaxItems == nil || *items.MaxItems != 20 {
		t.Fatalf("unexpected items bounds: %+v", items)
	}
	sNoTodos := rateMemorySchema(app.Served{Features: features.Set{features.Todos: false}})
	repKindEnum := sNoTodos.Properties["items"].Items.Properties["replacement"].Properties["kind"].Enum
	for _, v := range repKindEnum {
		if v == "todo" {
			t.Fatal("todo kind must be excluded when Todos feature is off")
		}
	}
}

func TestRateMemoryHandlerBatchAndStores(t *testing.T) {
	ctx := context.Background()
	a := newWorkspaceApp(t, "main")
	wsEng := a.Workspace.Engine

	repoID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "repo mem", Body: "unique repo memory body alpha", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	wsID, _, _, err := wsEng.Record(ctx, memory.NewMemory{
		Kind: memory.KindPreference, Title: "ws mem", Body: "unique workspace preference body beta",
	})
	if err != nil {
		t.Fatal(err)
	}

	// Batch with repo memory, workspace memory, and unknown ID.
	out, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{
			{ID: repoID, Verdict: "verified"},
			{ID: wsID, Verdict: "noisy", Reason: "too broad"},
			{ID: "missing-id", Verdict: "verified"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Results) != 3 {
		t.Fatalf("len(Results) = %d, want 3", len(out.Results))
	}
	if out.Results[0].Action != "verified" || out.Results[1].Action != "noisy" || out.Results[2].Action != "not_found" {
		t.Fatalf("unexpected actions: %+v", out.Results)
	}

	// Same session repeat is a no-op (unchanged).
	repOut, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{
			{ID: repoID, Verdict: "verified"},
		},
	})
	if err != nil || repOut.Results[0].Action != "unchanged" {
		t.Fatalf("repeat = %+v, err = %v", repOut, err)
	}

	// Validation errors reject cleanly.
	if _, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{Items: nil}); err == nil {
		t.Fatal("expected error for empty items")
	}
	if _, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{{ID: repoID, Verdict: "outdated", Reason: "   "}},
	}); err == nil {
		t.Fatal("expected error for whitespace reason on outdated")
	}
	if _, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{{ID: repoID, Verdict: "verified", Replacement: &RateReplacementInput{Body: "x"}}},
	}); err == nil {
		t.Fatal("expected error for replacement on verified")
	}

	// Inline replacement with near-dup body inherits kind & refs.
	origBody := "always run go vet before pushing commits to origin repository"
	repTargetID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindDecision, Title: "go vet", Body: origBody,
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "Makefile"}}, Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	repRes, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{{
			ID:      repTargetID,
			Verdict: "outdated",
			Reason:  "use golangci-lint",
			Replacement: &RateReplacementInput{
				Body: "always run go vet before pushing commits to remote repository",
			},
		}},
	})
	if err != nil || repRes.Results[0].Action != "superseded" || repRes.Results[0].ReplacementID == "" {
		t.Fatalf("repRes = %+v, err = %v", repRes, err)
	}
	repRec, err := a.Engine.GetByID(ctx, repRes.Results[0].ReplacementID)
	if err != nil {
		t.Fatal(err)
	}
	if repRec.Kind != memory.KindDecision || len(repRec.Refs) != 1 || repRec.Refs[0].Value != "Makefile" {
		t.Fatalf("unexpected inherited replacement: %+v", repRec)
	}

	// Explicit repo restriction excludes workspace memory.
	a.Repos = []*app.RepoContext{{
		Git:    gitctx.Context{RepoName: "extra", Worktree: t.TempDir(), Branch: "main"},
		Store:  a.Workspace.Store,
		Engine: wsEng,
	}}
	outRestricted, err := rateMemory(ctx, a, "mcp:s2", RateMemoryInput{
		Repo:  a.Git.RepoName,
		Items: []RateMemoryItemInput{{ID: wsID, Verdict: "verified"}},
	})
	if err != nil || outRestricted.Results[0].Action != "not_found" {
		t.Fatalf("restricted lookup = %+v, err = %v", outRestricted, err)
	}

	// Recall surfaces dispute caveat on disputed memory.
	dispID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Title: "disputed", Body: "unique_mcp_disputed_caveat_token", Branch: "main",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rateMemory(ctx, a, "mcp:s2", RateMemoryInput{
		Items: []RateMemoryItemInput{{ID: dispID, Verdict: "incorrect", Reason: "wrong default"}},
	}); err != nil {
		t.Fatal(err)
	}
	recalled, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: "unique_mcp_disputed_caveat_token"})
	if err != nil || len(recalled.Memories) != 1 {
		t.Fatalf("recall = %+v, err = %v", recalled, err)
	}
	if !strings.Contains(recalled.Memories[0].Caveat, "⚠ disputed (1/2): wrong default") {
		t.Fatalf("caveat = %q", recalled.Memories[0].Caveat)
	}
}

func TestRateMemoryExplicitEmptyRefsAndPartialBatchSync(t *testing.T) {
	ctx := context.Background()
	a := newWorkspaceApp(t, "main")
	a.SyncTrigger = make(chan struct{}, 2)

	// 1) Explicit empty ref arrays clear inherited anchors (whereas nil inherits).
	id, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Body: "old instruction with a stale anchor",
		Refs: []memory.Ref{{Type: memory.RefFile, Value: "stale.go"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{{
			ID: id, Verdict: "outdated", Reason: "anchor removed",
			Replacement: &RateReplacementInput{
				Body:    "updated instruction without anchors",
				Files:   []string{},
				Symbols: []string{},
				Tags:    []string{},
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := a.Engine.GetByID(ctx, out.Results[0].ReplacementID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Refs) != 0 {
		t.Fatalf("explicit empty refs inherited stale refs: %+v", rep.Refs)
	}
	// Drain SyncTrigger from the first call.
	select {
	case <-a.SyncTrigger:
	default:
		t.Fatal("expected SyncTrigger from replacement")
	}

	// 2) Earlier committed vote still triggers SignalSync when a later batch item fails.
	vID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindLearning, Body: "unique valid first batch row",
	})
	if err != nil {
		t.Fatal(err)
	}
	doneID, _, _, err := a.Engine.Record(ctx, memory.NewMemory{
		Kind: memory.KindTodo, Body: "unique completed task row",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.Store.DB.Exec(`UPDATE memories SET status='done' WHERE id=?`, doneID); err != nil {
		t.Fatal(err)
	}
	_, err = rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{
			{ID: vID, Verdict: "verified"},
			{ID: doneID, Verdict: "outdated", Reason: "done", Replacement: &RateReplacementInput{Body: "a replacement"}},
		},
	})
	if err == nil {
		t.Fatal("expected error replacing done memory")
	}
	select {
	case <-a.SyncTrigger:
	default:
		t.Fatal("committed first vote did not trigger background sync after later batch error")
	}
}
