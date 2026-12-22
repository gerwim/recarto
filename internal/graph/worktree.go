package graph

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// worktreeFiles is opened once for a scan. The implementation must reject
// paths outside its directory even when the checkout changes during a read.
type worktreeFiles interface {
	read(name string, buf *bytes.Buffer) ([]byte, error)
	Close() error
}

type portableWorktree struct{ *os.Root }

func openPortableWorktree(dir string) (worktreeFiles, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return portableWorktree{root}, nil
}

func (root portableWorktree) read(name string, buf *bytes.Buffer) ([]byte, error) {
	// Skip links and check for special files before opening a possible FIFO.
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	return readSourceBytes(f, info.Size(), buf)
}

func readSourceFile(worktree, path string) ([]byte, error) {
	root, err := openWorktree(worktree)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	return readRegular(root, path, &bytes.Buffer{})
}

// A worker can reuse its buffer once it has copied any matching passages.
func readRegular(root worktreeFiles, rel string, buf *bytes.Buffer) ([]byte, error) {
	name := filepath.FromSlash(rel)
	if !fs.ValidPath(rel) || !filepath.IsLocal(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	return root.read(name, buf)
}

func readSourceBytes(f io.Reader, size int64, buf *bytes.Buffer) ([]byte, error) {
	buf.Reset()
	// Leave room for ReadFrom to check EOF without growing a second time.
	// Don't trust a huge or sparse file's advertised size for allocation.
	buf.Grow(int(min(size, 1<<20)) + bytes.MinRead)
	if _, err := buf.ReadFrom(f); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
