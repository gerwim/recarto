package mcp

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/features"
	"github.com/gerwim/recarto/internal/gitctx"
	"github.com/gerwim/recarto/internal/ids"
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

func TestMCPAnchorDriftDetectionPrecedenceAndVerifyClear(t *testing.T) {
	ctx := context.Background()
	a := newTestApp(t, "main")
	wt := a.Git.Worktree

	src1 := []byte("package p\n\nfunc Target() int { return 1 }\n\nfunc Unrelated() int { return 10 }\n")
	if err := a.Graph.IndexFile(ctx, wt, "p.go", src1, 1, int64(len(src1))); err != nil {
		t.Fatal(err)
	}

	// record_memory snapshots both p.go and Target.
	recOut, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind:    "learning",
		Title:   "Target returns 1",
		Body:    "Target in p.go returns 1 reliably",
		Files:   []string{"p.go"},
		Symbols: []string{"Target"},
	})
	if err != nil {
		t.Fatal(err)
	}
	// record_bug also snapshots hashes.
	bugOut, err := recordBug(ctx, a, RecordBugInput{
		ErrorMessage: "Target returned wrong value",
		RootCause:    "off by one",
		Fix:          "return 1",
		File:         "p.go",
		Symbols:      []string{"Target"},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Editing Unrelated in p.go must NOT trigger drift because Target is also anchored (symbol-over-file rule).
	src2 := []byte("package p\n\nfunc Target() int { return 1 }\n\nfunc Unrelated() int { return 20 }\n")
	if err := a.Graph.ReindexFileIncremental(ctx, wt, "p.go", src2, 2, int64(len(src2))); err != nil {
		t.Fatal(err)
	}
	gotNoDrift, err := getMemory(ctx, a, GetMemoryInput{ID: recOut.ID})
	if err != nil || gotNoDrift.Memory.Caveat != "" {
		t.Fatalf("unrelated edit triggered caveat: %+v, err=%v", gotNoDrift.Memory, err)
	}

	// Editing Target's logic DOES trigger drift across get_memory, list_memory, recall_memory, search_bugs.
	src3 := []byte("package p\n\nfunc Target() int { return 2 }\n\nfunc Unrelated() int { return 20 }\n")
	if err := a.Graph.ReindexFileIncremental(ctx, wt, "p.go", src3, 3, int64(len(src3))); err != nil {
		t.Fatal(err)
	}
	wantSubstr := "⚠ anchored code changed since last verified: Target — verify and call rate_memory"

	gotDrifted, err := getMemory(ctx, a, GetMemoryInput{ID: recOut.ID})
	if err != nil || gotDrifted.Memory.Caveat != wantSubstr {
		t.Fatalf("getMemory caveat = %q, want %q (err=%v)", gotDrifted.Memory.Caveat, wantSubstr, err)
	}
	listed, err := listMemory(ctx, a, ListMemoryInput{})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range listed.Memories {
		if m.ID == recOut.ID && m.Caveat != wantSubstr {
			t.Fatalf("listMemory caveat = %q, want %q", m.Caveat, wantSubstr)
		}
	}
	recalled, err := recallMemory(ctx, a, RecallMemoryInput{TaskHint: "Target returns 1"})
	if err != nil {
		t.Fatal(err)
	}
	foundRecall := false
	for _, m := range recalled.Memories {
		if m.ID == recOut.ID {
			foundRecall = true
			if m.Caveat != wantSubstr {
				t.Fatalf("recallMemory caveat = %q, want %q", m.Caveat, wantSubstr)
			}
		}
	}
	if !foundRecall {
		t.Fatalf("expected %s in recall results", recOut.ID)
	}
	bugs, err := searchBugs(ctx, a, SearchBugsInput{Query: "Target returned wrong value"})
	if err != nil {
		t.Fatal(err)
	}
	foundBug := false
	for _, m := range bugs.Bugs {
		if m.ID == bugOut.ID {
			foundBug = true
			if m.Caveat != wantSubstr {
				t.Fatalf("searchBugs caveat = %q, want %q", m.Caveat, wantSubstr)
			}
		}
	}
	if !foundBug {
		t.Fatalf("expected %s in search_bugs results", bugOut.ID)
	}

	// Disputing takes precedence over drift.
	if _, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{{ID: recOut.ID, Verdict: "outdated", Reason: "check logic"}},
	}); err != nil {
		t.Fatal(err)
	}
	gotDisputed, err := getMemory(ctx, a, GetMemoryInput{ID: recOut.ID})
	if err != nil || !strings.HasPrefix(gotDisputed.Memory.Caveat, "⚠ disputed (1/") {
		t.Fatalf("expected dispute precedence over drift, got %q", gotDisputed.Memory.Caveat)
	}

	// Rating verified snapshots updated hash and clears drift caveat.
	if _, err := rateMemory(ctx, a, "mcp:s2", RateMemoryInput{
		Items: []RateMemoryItemInput{{ID: recOut.ID, Verdict: "verified"}},
	}); err != nil {
		t.Fatal(err)
	}
	gotCleared, err := getMemory(ctx, a, GetMemoryInput{ID: recOut.ID})
	if err != nil || gotCleared.Memory.Caveat != "" {
		t.Fatalf("expected cleared caveat after verify, got %q", gotCleared.Memory.Caveat)
	}
}

func TestShortIDResolutionAndAmbiguityAcrossMCPTools(t *testing.T) {
	ctx := context.Background()
	a := newWorkspaceApp(t, "main")

	// Record a learning, a todo, and a target to supersede.
	learnOut, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "learning", Title: "short learn", Body: "unique short learn body"})
	if err != nil {
		t.Fatal(err)
	}
	todoOut, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "todo", Title: "short todo", Body: "unique short todo body"})
	if err != nil {
		t.Fatal(err)
	}
	supTarget, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "decision", Title: "old dec", Body: "unique old decision body"})
	if err != nil {
		t.Fatal(err)
	}

	// get_memory accepts [xxxxxxxx], rate_memory accepts xxxxxxxx, complete_todo accepts >=6 prefix,
	// record_memory(supersedes_id) accepts [xxxxxxxx], forget_memory accepts xxxxxxxx.
	got, err := getMemory(ctx, a, GetMemoryInput{ID: "[" + ids.Short(learnOut.ID) + "]"})
	if err != nil || !got.Found || got.Memory.ID != learnOut.ID {
		t.Fatalf("getMemory short id = (%+v, %v), want %s", got, err, learnOut.ID)
	}

	rateOut, err := rateMemory(ctx, a, "mcp:s1", RateMemoryInput{
		Items: []RateMemoryItemInput{{ID: ids.Short(learnOut.ID), Verdict: "verified"}},
	})
	if err != nil || len(rateOut.Results) != 1 || rateOut.Results[0].ID != learnOut.ID || rateOut.Results[0].Action != "verified" {
		t.Fatalf("rateMemory short id = (%+v, %v), want verified %s", rateOut, err, learnOut.ID)
	}

	doneOut, err := completeTodo(ctx, a, CompleteTodoInput{ID: todoOut.ID[:18]})
	if err != nil || !doneOut.Completed {
		t.Fatalf("completeTodo short prefix = (%+v, %v), want Completed=true", doneOut, err)
	}

	supOut, err := recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Title: "new dec", Body: "unique new decision body",
		SupersedesID: "[" + ids.Short(supTarget.ID) + "]",
	})
	if err != nil || supOut.ID == "" {
		t.Fatalf("recordMemory supersedes short id = (%+v, %v)", supOut, err)
	}
	oldRec, _ := a.Engine.GetByID(ctx, supTarget.ID)
	if oldRec == nil || oldRec.Status != "superseded" {
		t.Fatalf("expected %s to be superseded, got %+v", supTarget.ID, oldRec)
	}

	forgetOut, err := forgetMemory(ctx, a, ForgetMemoryInput{ID: ids.Short(learnOut.ID), Reason: "cleanup"})
	if err != nil || !forgetOut.Forgotten {
		t.Fatalf("forgetMemory short id = (%+v, %v), want Forgotten=true", forgetOut, err)
	}

	// Cross-store ambiguity: two todos sharing suffix "beef5678" in repo and workspace.
	amb1 := "019f2cd8-0001-7abf-90ea-b1febeef5678"
	amb2 := "019f2cd8-0002-7abf-90ea-b1febeef5678"
	if _, err := a.Store.DB.ExecContext(ctx,
		`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
		 VALUES (?, 'todo', 'amb1', 'amb1 body', 'manual', 'active', 1000, 1000)`, amb1); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Workspace.Store.DB.ExecContext(ctx,
		`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
		 VALUES (?, 'todo', 'amb2', 'amb2 body', 'manual', 'active', 1000, 1000)`, amb2); err != nil {
		t.Fatal(err)
	}

	assertAmbiguous := func(name string, err error) {
		t.Helper()
		var amb *memory.AmbiguousIDError
		if !errors.As(err, &amb) || len(amb.Matches) < 2 {
			t.Fatalf("%s: expected AmbiguousIDError with >=2 matches, got %v", name, err)
		}
	}

	_, err = getMemory(ctx, a, GetMemoryInput{ID: "[beef5678]"})
	assertAmbiguous("getMemory", err)

	_, err = completeTodo(ctx, a, CompleteTodoInput{ID: "beef5678"})
	assertAmbiguous("completeTodo", err)

	_, err = forgetMemory(ctx, a, ForgetMemoryInput{ID: "beef5678"})
	assertAmbiguous("forgetMemory", err)

	// Insert a second matching ID in primary repo to test recordMemory ambiguity.
	amb3 := "019f2cd8-0003-7abf-90ea-b1febeef5678"
	if _, err := a.Store.DB.ExecContext(ctx,
		`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
		 VALUES (?, 'todo', 'amb3', 'amb3 body', 'manual', 'active', 1000, 1000)`, amb3); err != nil {
		t.Fatal(err)
	}
	_, err = recordMemory(ctx, a, RecordMemoryInput{
		Kind: "decision", Title: "sup amb", Body: "sup amb body", SupersedesID: "beef5678",
	})
	assertAmbiguous("recordMemory", err)

	// Atomic batch pre-resolution: item 0 is valid (supOut.ID), item 1 is ambiguous ("beef5678").
	// Item 0 must NOT be voted on when item 1 fails pre-resolution.
	_, err = rateMemory(ctx, a, "mcp:s2", RateMemoryInput{
		Items: []RateMemoryItemInput{
			{ID: ids.Short(supOut.ID), Verdict: "verified"},
			{ID: "beef5678", Verdict: "verified"},
		},
	})
	assertAmbiguous("rateMemory batch", err)
	after, _ := a.Engine.GetByID(ctx, supOut.ID)
	if after.UpvoteCount != 0 {
		t.Fatalf("batch ambiguity still mutated item 0: UpvoteCount = %d, want 0", after.UpvoteCount)
	}
	// Ambiguous forget/complete must have left amb1/amb2/amb3 active.
	for _, id := range []string{amb1, amb3} {
		r, _ := a.Engine.GetByID(ctx, id)
		if r == nil || r.Status != "active" {
			t.Fatalf("ambiguous op modified %s: %+v", id, r)
		}
	}
}
