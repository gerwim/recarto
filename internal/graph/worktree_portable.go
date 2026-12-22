//go:build !darwin && !linux

package graph

func openWorktree(dir string) (worktreeFiles, error) {
	return openPortableWorktree(dir)
}
