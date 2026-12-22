package fileio

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// OpenChild opens a single real directory entry. os.Root confines a
// lookup to its tree but ordinarily allows symlinks inside that tree.
func OpenChild(parent *os.Root, name string) (*os.Root, error) {
	if name == "." || !filepath.IsLocal(name) || filepath.Base(name) != name {
		return nil, &fs.PathError{Op: "open directory", Path: name, Err: fs.ErrInvalid}
	}
	before, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !before.IsDir() {
		return nil, fmt.Errorf("%s is not a directory: %w", name, fs.ErrInvalid)
	}
	child, err := parent.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	actual, err := child.Stat(".")
	if err == nil && !os.SameFile(before, actual) {
		err = fmt.Errorf("%s changed while opening", name)
	}
	if err != nil {
		_ = child.Close()
		return nil, err
	}
	return child, nil
}

// OpenPath opens a regular file beneath root without following links in
// any component. Retain at most one parent between steps of a deep path.
func OpenPath(root *os.Root, path string) (*os.File, os.FileInfo, error) {
	if !filepath.IsLocal(path) || filepath.Clean(path) != path {
		return nil, nil, &fs.PathError{Op: "open", Path: path, Err: fs.ErrInvalid}
	}
	dir := root
	for {
		name, rest, more := strings.Cut(path, string(filepath.Separator))
		if !more {
			if dir != root {
				defer func() { _ = dir.Close() }()
			}
			return openRegular(dir, name, nil)
		}
		next, err := OpenChild(dir, name)
		if dir != root {
			_ = dir.Close()
		}
		if err != nil {
			return nil, nil, err
		}
		dir, path = next, rest
	}
}
