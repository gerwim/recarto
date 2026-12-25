package graph

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gerwim/recarto/internal/parse"
)

// AttemptEnv is set on every git call an index attempt makes while it holds the
// worktree's index lock, to a value unique to that attempt. Recarto never reads
// it: it lets a git wrapper tell an attempt's calls from file discovery.
const AttemptEnv = "RECARTO_INDEX_ATTEMPT"

// gitCmd is `git -C root args…`, marked as part of attempt when attempt is set.
func gitCmd(ctx context.Context, attempt, root string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", root}, args...)...)
	// A child of a git wrapper can keep git's output open after git is gone; a cancelled call must not wait for it.
	cmd.WaitDelay = 100 * time.Millisecond
	if attempt != "" {
		cmd.Env = append(os.Environ(), AttemptEnv+"="+attempt)
	}
	return cmd
}

// NewSource returns the best file Source for root: a git-aware source that honors
// .gitignore when root is inside a git repo, falling back to a plain filesystem
// walk (FSSource) otherwise.
func NewSource(root string) Source { return gitSource{root: root} }

// gitSource enumerates a worktree's supported files via `git ls-files`
// (tracked + untracked-but-not-ignored), so .gitignore is honored. Outside a
// git repo (or without git) it falls back to FSSource. attempt marks its git
// calls as part of an index attempt.
type gitSource struct{ root, attempt string }

// inAttempt returns src with its git calls marked as part of attempt.
func inAttempt(src Source, attempt string) Source {
	if s, ok := src.(gitSource); ok {
		s.attempt = attempt
		return s
	}
	return src
}

// lsFiles lists root's tracked and untracked-but-not-ignored files, limited to
// paths when given.
func lsFiles(ctx context.Context, root, attempt string, paths ...string) ([]string, error) {
	return gitFileList(ctx, root, attempt, true, paths)
}

func gitFileList(ctx context.Context, root, attempt string, untracked bool, paths []string) ([]string, error) {
	args := []string{"--literal-pathspecs", "ls-files", "--cached"}
	if untracked {
		args = append(args, "--others", "--exclude-standard")
	}
	args = append(args, "-z")
	if len(paths) > 0 {
		args = append(append(args, "--"), paths...)
	}
	var stderr bytes.Buffer
	cmd := gitCmd(ctx, attempt, root, args...)
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("git ls-files in %s: %w: %s", root, err, msg)
		}
		return nil, fmt.Errorf("git ls-files in %s: %w", root, err)
	}
	var rels []string
	for _, rel := range strings.Split(string(out), "\x00") {
		if rel != "" {
			rels = append(rels, rel)
		}
	}
	return rels, nil
}

// indexable reports whether rel, as git lists it under root, is a file an
// index takes in, with its entry.
func indexable(root, rel string) (FileEntry, bool) {
	if _, ok := parse.LangForExt(rel); !ok {
		return FileEntry{}, false
	}
	info, err := fileAt(root, rel)
	if err != nil || info == nil {
		// Listed but gone (e.g. deleted but staged), or a stat failure: the
		// index could not read it either.
		return FileEntry{}, false
	}
	return sourceEntry(rel, info), true
}

// fileAt returns the file at slash-separated rel under root, or nil when the
// path holds none: it is missing, an ancestor of it is no longer a directory,
// or it is not a regular file. Other stat failures are returned.
func fileAt(root, rel string) (fs.FileInfo, error) {
	info, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return nil, nil
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular():
		return nil, nil
	}
	return info, nil
}

// inGitRepo reports whether root lies in a git repository.
func inGitRepo(ctx context.Context, root, attempt string) bool {
	if gitCmd(ctx, attempt, root, "rev-parse", "--git-dir").Run() == nil {
		return true
	}
	// git itself may be what fails; a .git entry at root or above still shows
	// a repository, whose listing a walk would get wrong.
	return hasGitDir(root)
}

func hasGitDir(root string) bool {
	if os.Getenv("GIT_DIR") != "" {
		return true
	}
	dir, err := filepath.Abs(root)
	if err != nil {
		dir = root
	}
	for {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return true
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return false
		}
		dir = parent
	}
}

func (s gitSource) List() ([]FileEntry, error) {
	return s.list(context.Background())
}

// An edit can be both made and undone during a long index. In that case
// two clean Git statuses can agree even if we parsed a temporary file.
// Verify the paths and file stats observed by the parser as well. This
// is only needed before publishing a new token, never on a cache hit.
func (s gitSource) matches(ctx context.Context, token string, listed []FileEntry) bool {
	if WorktreeToken(ctx, s.root, s.attempt) != token {
		return false
	}
	current, err := s.list(ctx)
	return err == nil && slices.Equal(listed, current)
}

func (s gitSource) list(ctx context.Context) ([]FileEntry, error) {
	rels, err := lsFiles(ctx, s.root, s.attempt)
	if err != nil {
		// Inside git a failed listing proves nothing about the files; walking
		// instead would index what .gitignore hides.
		if inGitRepo(ctx, s.root, s.attempt) {
			return nil, err
		}
		return FSSource{Root: s.root}.List()
	}
	var entries []FileEntry
	for _, rel := range rels {
		if fe, ok := indexable(s.root, rel); ok {
			entries = append(entries, fe)
		}
	}
	return entries, nil
}

func (s gitSource) Read(path string) ([]byte, error) {
	return readSourceFile(s.root, path)
}

// ReindexEditedFile applies the same path rules as a full index to a
// post-edit hook. In particular, a hook for an ignored file must not add
// that file to an otherwise clean index.
func (e *Engine) ReindexEditedFile(ctx context.Context, worktree, path string) error {
	if !filepath.IsLocal(path) {
		return nil
	}
	fe, ok := indexable(worktree, path)
	if !ok {
		return nil
	}
	paths, err := lsFiles(ctx, worktree, "", path)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if inGitRepo(ctx, worktree, "") {
			return err
		}
		for dir := range strings.SplitSeq(filepath.ToSlash(filepath.Dir(path)), "/") {
			if skipDir[dir] {
				return nil
			}
		}
	} else if !slices.Contains(paths, path) {
		return nil
	}
	src, err := readSourceFile(worktree, path)
	if err != nil {
		// The file may have vanished between the edit and the hook.
		return nil
	}
	return e.reindexEntry(ctx, worktree, fe, src)
}

// HasCode reports whether root holds a file an index of root would take in, listing in root's
// git scope as the index does — git ls-files inside git, the filesystem walk outside — and stops
// at the first such file. Inside git, candidates (paths the caller believes hold code) are
// listed first in one narrow call; only if none is still listed is the whole worktree listed.
// Outside git the walk decides. Its git calls carry no attempt marker. An error means root
// could not be listed, which proves nothing.
func HasCode(ctx context.Context, root string, nonGit bool, candidates ...string) (bool, error) {
	if nonGit {
		found := false
		err := walkCode(ctx, root, func(string, fs.DirEntry) (bool, error) {
			found = true
			return true, nil
		})
		return found, err
	}
	holdsCode := func(rels []string) bool {
		for _, rel := range rels {
			if _, ok := indexable(root, rel); ok {
				return true
			}
		}
		return false
	}
	if len(candidates) > 0 {
		rels, err := lsFiles(ctx, root, "", candidates...)
		if err != nil {
			return false, err
		}
		if holdsCode(rels) {
			return true, nil
		}
	}
	rels, err := lsFiles(ctx, root, "")
	if err != nil {
		return false, err
	}
	return holdsCode(rels), nil
}

// WorktreeToken fingerprints HEAD, the index and pending edits. An empty
// token means Git could not provide a complete snapshot and the caller
// must reconcile. The hook and indexer use the same stat precision.
func WorktreeToken(ctx context.Context, root, attempt string) string {
	return worktreeToken(ctx, root, attempt, false)
}

// IndexToken allows foreground `recarto index` to use Git's normal
// stat-cache refresh. Otherwise a fresh checkout can force every later
// status check to re-read unchanged files. Respect GIT_OPTIONAL_LOCKS
// from the caller. Hooks, background work and queries remain read-only.
func IndexToken(ctx context.Context, root string) string {
	return worktreeToken(ctx, root, "", true)
}

// At a worktree root, normal status without a pathspec can reuse Git's
// untracked cache. A collapsed directory alone cannot identify edits to
// existing files inside it. Expand those paths with Git's ignore rules.
// Subdirectory callers still need the pathspec and full enumeration.
func worktreeStatus(ctx context.Context, root, attempt string, foreground, atRoot bool) ([]byte, error) {
	status := func(all bool) ([]byte, error) {
		args := []string{"status", "--porcelain=v2", "--branch", "--no-ahead-behind", "--no-renames", "-z"}
		if all {
			args = append(args, "--untracked-files=all", "--", ".")
		} else {
			args = append(args, "--untracked-files=normal")
		}
		cmd := gitCmd(ctx, attempt, root, args...)
		if !foreground {
			cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0")
		}
		return cmd.Output()
	}
	data, err := status(!atRoot)
	if err != nil || !atRoot {
		return data, err
	}
	// Remove directory placeholders. Their mtimes also change for
	// ignored files, which should leave the token untouched.
	var dirs []string
	kept := data[:0]
	for record := range bytes.SplitSeq(data, []byte{0}) {
		if bytes.HasPrefix(record, []byte("? ")) && bytes.HasSuffix(record, []byte("/")) {
			dirs = append(dirs, string(record[2:]))
		} else if len(record) > 0 {
			kept = append(kept, record...)
			kept = append(kept, 0)
		}
	}
	if len(dirs) == 0 {
		return data, nil
	}
	paths, err := lsFiles(ctx, root, attempt, dirs...)
	if err != nil {
		// In particular, the path list can exceed the OS argument limit.
		return status(true)
	}
	for _, path := range paths {
		kept = append(kept, '?', ' ')
		kept = append(kept, path...)
		kept = append(kept, 0)
	}
	return kept, nil
}

func worktreeToken(ctx context.Context, root, attempt string, foreground bool) string {
	_, gitErr := os.Lstat(filepath.Join(root, ".git"))
	status, err := worktreeStatus(ctx, root, attempt, foreground, gitErr == nil)
	if err != nil {
		return ""
	}
	// Porcelain paths are always relative to the repository root, even
	// when the caller indexes only a subdirectory.
	if gitErr != nil {
		top, err := gitCmd(ctx, attempt, root, "rev-parse", "--show-toplevel").Output()
		if err != nil {
			return ""
		}
		root = strings.TrimSuffix(string(top), "\n")
	}

	h := sha256.New()
	h.Write(status)
	var head bool
	for record := range strings.SplitSeq(string(status), "\x00") {
		if record == "" || record[0] == '#' {
			head = head || strings.HasPrefix(record, "# branch.oid ")
			continue
		}
		path := statusPath(record)
		if !filepath.IsLocal(path) || ctx.Err() != nil {
			return ""
		}
		info, err := os.Stat(filepath.Join(root, filepath.FromSlash(path)))
		if err == nil {
			_, _ = fmt.Fprintf(h, "\x00%s\x00%d\x00%d", path, info.ModTime().UnixNano(), info.Size())
			if stat := statOf(info); stat != (sourceStat{}) {
				_, _ = fmt.Fprintf(h, "\x00%d\x00%d", stat.inode, stat.ctime)
			}
		} else if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
			return ""
		}
	}
	if !head {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// statusPath removes only Git's fixed metadata fields. The path itself can
// contain leading spaces, tabs, newlines or the text " -> ".
func statusPath(record string) string {
	var fields int
	switch record[0] {
	case '1': // ordinary: type, XY, submodule, three modes, two object IDs
		fields = 8
	case 'u': // unmerged: type, XY, submodule, four modes, three object IDs
		fields = 10
	case '?':
		fields = 1
	default:
		return ""
	}
	for range fields {
		_, record, _ = strings.Cut(record, " ")
	}
	return record
}
