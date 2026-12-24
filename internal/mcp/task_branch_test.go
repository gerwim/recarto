package mcp

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gerwim/recarto/internal/app"
	"github.com/gerwim/recarto/internal/graph"
)

func branchGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.CommandContext(t.Context(), "git", args...)
	c.Dir = dir
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %s (%v)", args, out, err)
	}
	return strings.TrimSpace(string(out))
}

func TestTaskMemoryBranchSwitchAndSupersession(t *testing.T) {
	clearRecartoEnv(t)
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	wt := t.TempDir()
	initGitRepo(t, wt, "PackOrders")
	ctx := t.Context()
	open := func(dir string) *app.App {
		t.Helper()
		a, err := app.Open(app.Config{CWD: dir})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = a.Close() })
		if err := a.Graph.ReconcileIfStale(ctx, dir, graph.NewSource(dir), graph.IndexToken(ctx, dir)); err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := open(wt)
	opening := a.Git.Branch
	save := func(title, body, previous, branch string) string {
		t.Helper()
		got, err := recordMemory(ctx, a, RecordMemoryInput{Kind: "decision", Title: title,
			Body: body, Symbols: []string{"PackOrders"}, SupersedesID: previous})
		if err != nil {
			t.Fatal(err)
		}
		note, err := a.Engine.GetByID(ctx, got.ID)
		if err != nil || note == nil || note.Branch != branch {
			t.Fatalf("expected a note on %q, got %+v (%v)", branch, note, err)
		}
		return got.ID
	}
	check := func(client *app.App, want string, otherBranch bool) {
		t.Helper()
		got, err := GetTaskContext(ctx, client, TaskContextInput{
			Task: "Why did we choose this packaging for `PackOrders`?", Evidence: "auto_v1",
		})
		if err != nil || len(got.Memories) != 1 || got.Memories[0].ID != want {
			t.Fatalf("expected only the active decision: %+v (%v)", got, err)
		}
		if strings.Contains(got.Memories[0].Caveat, "different branch") != otherBranch {
			t.Fatalf("different branch=%t: %+v", otherBranch, got.Memories[0])
		}
	}
	first := save("Packaging", "Use paper because the depot recycles it.", "", opening)
	check(a, first, false)
	branchGit(t, wt, "switch", "-q", "-c", "shipping/reusable")
	check(a, first, true)
	next := save("Reusable packing", "Choose returnable crates for temperature control.", first, "shipping/reusable")
	check(a, next, false)

	// A second client on the same store is still on the original branch.
	linked := filepath.Join(t.TempDir(), "linked")
	branchGit(t, wt, "worktree", "add", "-q", linked, opening)
	b := open(linked)
	check(b, next, true)
	branchGit(t, linked, "switch", "-q", "--detach")
	branchGit(t, wt, "switch", "-q", opening)
	check(a, next, true)
	check(b, next, true)
	detached := "detached@" + branchGit(t, linked, "rev-parse", "--short", "HEAD")
	bug, err := recordBug(ctx, b, RecordBugInput{
		ErrorMessage: "Packing station offline", RootCause: "Controller rebooted", Fix: "Wait for the ready signal",
	})
	if err != nil {
		t.Fatal(err)
	}
	stored, err := a.Engine.GetByID(ctx, bug.ID)
	if err != nil || stored == nil || stored.Branch != detached {
		t.Fatalf("shared bug should identify its detached worktree: %+v (%v)", stored, err)
	}
	rating, err := rateMemory(ctx, b, "session", RateMemoryInput{Items: []RateMemoryItemInput{{
		ID: next, Verdict: "outdated", Reason: "New thermal requirements",
		Replacement: &RateReplacementInput{Title: "Cold chain", Body: "Insulate with cork."},
	}}})
	if err != nil || len(rating.Results) != 1 || rating.Results[0].ReplacementID == "" {
		t.Fatalf("replace decision: %+v (%v)", rating, err)
	}
	stored, err = a.Engine.GetByID(ctx, rating.Results[0].ReplacementID)
	if err != nil || stored == nil || stored.Branch != detached {
		t.Fatalf("replacement should identify its detached worktree: %+v (%v)", stored, err)
	}
	if a.Git.Branch != opening || b.Git.Branch != opening {
		t.Fatal("reading current branches mutated the shared startup identities")
	}
}

func TestTaskMemoryBranchOfServedRepo(t *testing.T) {
	a, _, repo := servedApp(t, "team")
	ctx := t.Context()
	branchGit(t, repo, "switch", "-q", "-c", "billing/receipts")
	rc, err := repoTarget(a, "repo2")
	if err != nil {
		t.Fatal(err)
	}
	for _, input := range []RecordMemoryInput{
		{Kind: "decision", Repo: "repo2", Body: "Attach a receipt after settlement."},
		{Kind: "learning", Repo: "repo2", Global: true, Body: "Failed payments enter the retry queue."},
		{Kind: "preference", Scope: scopeWorkspace, Body: "Keep change descriptions concise."},
	} {
		out, err := recordMemory(ctx, a, input)
		if err != nil {
			t.Fatal(err)
		}
		eng, want := rc.Engine, "billing/receipts"
		if input.Global {
			want = ""
		} else if input.Scope == scopeWorkspace {
			eng, want = a.Workspace.Engine, ""
		}
		stored, err := eng.GetByID(ctx, out.ID)
		if err != nil || stored == nil || stored.Branch != want {
			t.Fatalf("want branch %q for %+v, got %+v (%v)", want, input, stored, err)
		}
	}
}
