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
	// --cached: tracked; --others: untracked; --exclude-standard: respect
	// .gitignore/.git/info/exclude; -z: NUL-separated (handles spaces).
	args := []string{"--literal-pathspecs", "ls-files", "--cached", "--others", "--exclude-standard", "-z"}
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
	return FileEntry{Path: rel, Mtime: info.ModTime().UnixNano(), Size: info.Size()}, true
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
	ctx := context.Background()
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
	return e.ReindexFileIncremental(ctx, worktree, path, src, fe.Mtime, fe.Size)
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

// WorktreeToken fingerprints HEAD, the index and pending edits with one
// Git call. Empty means Git could not provide a complete snapshot, so the
// caller must reconcile. The hook and indexer use the same stat precision.
func WorktreeToken(ctx context.Context, root, attempt string) string {
	// v2 includes the HEAD object ID even in a clean checkout. -z preserves
	// paths byte-for-byte. Report every untracked file, including those in
	// new directories, and request separate add/delete records for renames.
	cmd := gitCmd(ctx, attempt, root, "status", "--porcelain=v2", "--branch",
		"--no-ahead-behind", "--no-renames", "--untracked-files=all", "-z", "--", ".")
	cmd.Env = append(cmd.Environ(), "GIT_OPTIONAL_LOCKS=0")
	status, err := cmd.Output()
	if err != nil {
		return ""
	}
	// Porcelain paths are always relative to the repository root, even
	// when the caller indexes only a subdirectory.
	if _, err := os.Lstat(filepath.Join(root, ".git")); err != nil {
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
			fmt.Fprintf(h, "\x00%s\x00%d\x00%d", path, info.ModTime().UnixNano(), info.Size())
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
