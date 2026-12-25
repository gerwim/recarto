// Package gitctx resolves the git identity of the working directory:
// a stable per-repo id (shared across worktrees), branch, worktree, and root commit.
package gitctx

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Context describes the resolved repo/worktree/branch identity.
type Context struct {
	RepoID     string // 16 hex chars; stable across worktrees of the same repo
	RepoName   string // human-readable (basename of worktree root or cwd)
	Branch     string // current branch, "detached@<sha>", or "(none)"
	Worktree   string // absolute worktree root (distinct per worktree)
	RootCommit string // first root commit sha (empty if non-git)
	NonGit     bool   // true when not inside a git repo
}

// CurrentBranch refreshes the branch for a long-lived client without
// modifying the shared identity, switching stores or walking history.
// Most requests only need to compare HEAD with the opening branch.
// Ask Git for the exact short name after a switch, including detached
// checkouts. If Git is unavailable, preserve the original best effort.
func (gc Context) CurrentBranch(ctx context.Context) string {
	if gc.NonGit || gc.Worktree == "" || ctx.Err() != nil {
		return gc.Branch
	}
	if !gitOverrides() {
		s, ok := stampOf(gc.Worktree)
		if ok && s.Top != gc.Worktree {
			return gc.Branch
		}
		head := strings.TrimSpace(s.HeadContent)
		if ok && (head == "ref: refs/heads/"+gc.Branch || sameDetachedHEAD(gc.Branch, head)) {
			return gc.Branch
		}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	run := func(args ...string) (string, bool) {
		cmd := exec.CommandContext(ctx, "git", args...)
		cmd.Dir = gc.Worktree
		cmd.WaitDelay = 100 * time.Millisecond
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err == nil
	}
	if branch, ok := run("symbolic-ref", "--short", "-q", "HEAD"); ok && branch != "" {
		return branch
	}
	if sha, ok := run("rev-parse", "--short", "HEAD"); ok && sha != "" {
		return "detached@" + sha
	}
	return gc.Branch
}

func sameDetachedHEAD(branch, head string) bool {
	sha, detached := strings.CutPrefix(branch, "detached@")
	return detached && len(sha) > 0 && strings.HasPrefix(head, sha)
}

// Runner runs `git <args...>` and returns trimmed stdout.
type Runner interface {
	Run(args ...string) (string, error)
}

// Real runs git via os/exec inside dir.
type Real struct{ Dir string }

// Run executes git in r.Dir and returns trimmed combined stdout.
func (r Real) Run(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = r.Dir
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// LiveWorktrees returns the absolute paths of this repo's git worktrees, from
// `git worktree list --porcelain` (one block per worktree; the path is on the
// "worktree " line). Callers use it as the authoritative live set when pruning
// stored graph data for deleted worktrees.
func LiveWorktrees(r Runner) ([]string, error) {
	out, err := r.Run("worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var paths []string
	for line := range strings.SplitSeq(out, "\n") {
		if p, ok := strings.CutPrefix(line, "worktree "); ok && p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

func repoIDFromCommonDir(commonDir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(commonDir)))
	return hex.EncodeToString(sum[:])[:16]
}

// NonGitID is the repo id of dir outside git: the key of the store a session
// in dir uses while dir is not inside a git repository.
func NonGitID(dir string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(dir)))
	return hex.EncodeToString(sum[:])[:16]
}

// Resolve derives the identity for cwd using the given Runner.
func Resolve(r Runner, cwd string) (Context, error) {
	commonDir, err := r.Run("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil || commonDir == "" {
		return Context{
			RepoID:   NonGitID(cwd),
			RepoName: filepath.Base(cwd),
			Branch:   "(none)",
			Worktree: cwd,
			NonGit:   true,
		}, nil
	}

	ctx := Context{RepoID: repoIDFromCommonDir(commonDir)}

	if top, err := r.Run("rev-parse", "--show-toplevel"); err == nil && top != "" {
		ctx.Worktree = top
		ctx.RepoName = filepath.Base(top)
	} else {
		ctx.Worktree = cwd
		ctx.RepoName = filepath.Base(cwd)
	}

	branch, err := r.Run("symbolic-ref", "--short", "-q", "HEAD")
	if err != nil || branch == "" {
		sha, _ := r.Run("rev-parse", "--short", "HEAD")
		if sha == "" {
			sha = "unknown"
		}
		ctx.Branch = "detached@" + sha
	} else {
		ctx.Branch = branch
	}

	ctx.RootCommit = RootCommit(r)

	return ctx, nil
}

// RootCommit returns the first root commit HEAD reaches, "" when there is none.
func RootCommit(r Runner) string {
	root, err := r.Run("rev-list", "--max-parents=0", "HEAD")
	if err != nil {
		return ""
	}
	// A repo can have multiple root commits; take the first line.
	if i := strings.IndexByte(root, '\n'); i >= 0 {
		root = root[:i]
	}
	return strings.TrimSpace(root)
}

// HasCommit reports whether the repository r runs in holds commit sha, asking git
// now, never the identity cache. A failing git call reports false: the caller
// then treats the checkout as another repository and leaves its records alone.
func HasCommit(r Runner, sha string) bool {
	_, err := r.Run("cat-file", "-e", sha+"^{commit}")
	return err == nil
}
