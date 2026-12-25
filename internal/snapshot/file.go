package snapshot

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"github.com/gerwim/recarto/internal/fileio"
	"github.com/gerwim/recarto/internal/memory"
)

const (
	directory = ".recarto"
	filename  = "memory.jsonl"
)

// Path is the display path for the portable snapshot in a worktree.
func Path(worktree string) string { return filepath.Join(worktree, directory, filename) }

// Keep the worktree and its snapshot directory open during path resolution.
// A checkout can supply links in either position, including on session start.
func snapshotDir(worktree string, create bool) (*os.Root, error) {
	root, err := os.OpenRoot(worktree)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if create {
		if err := root.Mkdir(directory, 0755); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return fileio.OpenChild(root, directory)
}

// Open opens the worktree's regular snapshot file. The caller closes it.
func Open(worktree string) (*os.File, error) {
	dir, err := snapshotDir(worktree, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	return fileio.OpenRegular(dir, filename, nil)
}

// WriteFile writes a complete snapshot before replacing any previous file.
func WriteFile(ctx context.Context, eng *memory.Engine, worktree string) (int, error) {
	dir, err := snapshotDir(worktree, true)
	if err != nil {
		return 0, err
	}
	defer func() { _ = dir.Close() }()
	var count int
	_, err = fileio.Replace(ctx, dir, filename, func(w io.Writer) error {
		var err error
		count, err = Export(ctx, eng, w)
		return err
	})
	if err != nil {
		return 0, err
	}
	return count, nil
}
