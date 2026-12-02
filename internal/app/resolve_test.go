package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gerwim/recarto/internal/ids"
	"github.com/gerwim/recarto/internal/memory"
	"github.com/gerwim/recarto/internal/store"
)

func TestResolveMemoryIDCrossStore(t *testing.T) {
	t.Setenv("RECARTO_CACHE_DIR", t.TempDir())
	t.Setenv("RECARTO_SYNC_URL", "")
	t.Setenv("RECARTO_SYNC_KEY", "")

	base := t.TempDir()
	repo1 := filepath.Join(base, "repo1")
	repo2 := filepath.Join(base, "repo2")
	for _, d := range []string{repo1, repo2} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
		initGitRepo(t, d)
	}
	t.Setenv("RECARTO_REPOS", repo2)
	t.Setenv("RECARTO_WORKSPACE", "ws-cross-store")

	ctx := context.Background()
	a, err := Open(Config{CWD: repo1})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close() }()

	idPrimary, _, _, err := a.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Body: "primary memory unique one"})
	if err != nil {
		t.Fatal(err)
	}
	idExtra, _, _, err := a.Repos[0].Engine.Record(ctx, memory.NewMemory{Kind: memory.KindLearning, Body: "extra repo memory unique two"})
	if err != nil {
		t.Fatal(err)
	}
	idWS, _, _, err := a.Workspace.Engine.Record(ctx, memory.NewMemory{Kind: memory.KindPreference, Body: "workspace memory unique three"})
	if err != nil {
		t.Fatal(err)
	}

	targets := a.MemoryTargets()

	// Unique short IDs resolve to the right store (primary, extra repo, workspace).
	for _, tc := range []struct {
		wantID string
		wantWS bool
		wantR  string
	}{
		{idPrimary, false, a.Git.RepoID},
		{idExtra, false, a.Repos[0].Git.RepoID},
		{idWS, true, ""},
	} {
		res, ok, err := ResolveMemoryID(ctx, targets, "["+ids.Short(tc.wantID)+"]")
		if err != nil || !ok || res.ID != tc.wantID {
			t.Fatalf("ResolveMemoryID(%s) = (%+v, %v, %v), want id=%s", ids.Short(tc.wantID), res, ok, err, tc.wantID)
		}
		if res.Target.Workspace != tc.wantWS {
			t.Fatalf("Workspace = %v, want %v", res.Target.Workspace, tc.wantWS)
		}
		if !tc.wantWS && res.Target.Repo.Git.RepoID != tc.wantR {
			t.Fatalf("RepoID = %s, want %s", res.Target.Repo.Git.RepoID, tc.wantR)
		}
	}

	// Not-found returns (zero, false, nil).
	if _, ok, err := ResolveMemoryID(ctx, targets, "deadbeef"); err != nil || ok {
		t.Fatalf("ResolveMemoryID(missing) = (ok=%v, err=%v), want (false, nil)", ok, err)
	}

	// Cross-store ambiguity: insert two memories sharing an 8-char suffix in repo1 and workspace.
	sharedSuffix := "cafe1234"
	amb1 := "019f2cd8-ebcd-7abf-90ea-b1fe" + sharedSuffix
	amb2 := "019f2cda-0001-7abf-90ea-b1fe" + sharedSuffix
	for _, pair := range []struct {
		st *store.Store
		id string
	}{
		{a.Store, amb1},
		{a.Workspace.Store, amb2},
	} {
		if _, err := pair.st.DB.ExecContext(ctx,
			`INSERT INTO memories (id, kind, title, body, source, status, created_at, updated_at)
			 VALUES (?, 'learning', 'amb', 'amb body', 'manual', 'active', 1000, 1000)`,
			pair.id); err != nil {
			t.Fatal(err)
		}
	}

	_, ok, err := ResolveMemoryID(ctx, targets, sharedSuffix)
	var amb *memory.AmbiguousIDError
	if ok || !errors.As(err, &amb) {
		t.Fatalf("ResolveMemoryID(cross-store ambiguous) = (ok=%v, err=%v), want AmbiguousIDError", ok, err)
	}
	if len(amb.Matches) != 2 || amb.Matches[0] != amb1 || amb.Matches[1] != amb2 {
		t.Fatalf("AmbiguousIDError.Matches = %v, want [%s %s]", amb.Matches, amb1, amb2)
	}

	// Exact full UUID still resolves without ambiguity.
	res, ok, err := ResolveMemoryID(ctx, targets, amb2)
	if err != nil || !ok || res.ID != amb2 || !res.Target.Workspace {
		t.Fatalf("ResolveMemoryID(exact amb2) = (%+v, %v, %v), want amb2 in workspace", res, ok, err)
	}
}
