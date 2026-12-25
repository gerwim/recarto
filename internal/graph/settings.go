package graph

import (
	"cmp"
	"context"
	"slices"

	"github.com/gerwim/recarto/internal/configsearch"
)

const (
	maxSettingFiles = 128
	maxSettingFile  = 192 << 10
	maxSettings     = 5
)

// Settings consults live, Git-visible declarations. It needs no parser
// entry in files, and does not persist any configuration values.
func (e *Engine) Settings(ctx context.Context, worktree string, q configsearch.Query, excludeTests bool) ([]configsearch.Match, bool, error) {
	paths, err := e.settingPaths(ctx, worktree, q)
	if err != nil {
		return nil, true, err
	}
	type candidate struct {
		path     string
		priority int
	}
	var files []candidate
	for _, name := range paths {
		if ctx.Err() != nil {
			return nil, true, ctx.Err()
		}
		priority, ok := q.FilePriority(name)
		if !ok || excludeTests && isTestPath(name) || !q.Scoped() && (isGeneratedPath(name) || isFixturePath(name) || isTestPath(name)) {
			continue
		}
		files = append(files, candidate{name, priority})
	}
	slices.SortStableFunc(files, func(a, b candidate) int { return cmp.Compare(b.priority, a.priority) })
	root, err := openWorktree(worktree)
	if err != nil {
		return nil, true, &ListError{Err: err}
	}
	defer root.Close()
	reader := evidenceReader{root: root, remaining: MaxEvidenceBytes}
	best := q.Select(maxSettings)
	partial := len(files) > maxSettingFiles
	for _, file := range files[:min(len(files), maxSettingFiles)] {
		if ctx.Err() != nil {
			break
		}
		src, ok := reader.live(file.path, maxSettingFile)
		if !ok || !best.Consider(file.path, src) {
			partial = true
		}
	}
	matches, more := best.Matches()
	return matches, partial || more || ctx.Err() != nil, ctx.Err()
}

// Keep the non-Git directory exclusions and live ignore checks. In a
// checkout a qualified path needs no walk over unrelated directories.
func (e *Engine) settingPaths(ctx context.Context, worktree string, q configsearch.Query) ([]string, error) {
	paths := q.ExactPaths()
	if len(paths) == 0 || !hasGitDir(worktree) {
		return e.contentPaths(ctx, worktree, "")
	}
	listed, err := liveGitPaths(ctx, worktree, paths...)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(paths, func(p string) bool { return !listed[p] }), nil
}
