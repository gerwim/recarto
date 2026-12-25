package graph

import (
	"bytes"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"

	"github.com/gerwim/recarto/internal/fileio"
)

// worktreeFiles is opened once for a scan. The implementation must reject
// paths outside its directory even when the checkout changes during a read.
type worktreeFiles interface {
	open(name string) (sourceFile, int64, error)
	Close() error
}

// Keep the checked descriptor open for every pass over this version.
type sourceFile interface {
	io.ReaderAt
	io.Closer
}

type portableWorktree struct{ *os.Root }

func openPortableWorktree(dir string) (worktreeFiles, error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return portableWorktree{root}, nil
}

func (root portableWorktree) open(name string) (sourceFile, int64, error) {
	f, info, err := fileio.OpenPath(root.Root, name)
	if err != nil {
		return nil, 0, err
	}
	return f, info.Size(), nil
}

// openWorklistReader pins one root for all parse workers. Each call opens
// and verifies the file again, and returns independently owned bytes. Match
// only the built-in sources so a wrapper's Read is never bypassed.
func openWorklistReader(src Source) (read func(string) ([]byte, error), done func(), err error) {
	var dir string
	switch s := src.(type) {
	case gitSource:
		dir = s.root
	case FSSource:
		dir = s.Root
	case *FSSource:
		dir = s.Root
	default:
		return src.Read, func() {}, nil
	}
	root, err := openWorktree(dir)
	if err != nil {
		return nil, nil, err
	}
	return func(path string) ([]byte, error) {
		return readRegular(root, path, &bytes.Buffer{})
	}, func() { _ = root.Close() }, nil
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
	f, size, err := openRegular(root, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	return readSourceBytes(f, size, buf)
}

func openRegular(root worktreeFiles, rel string) (sourceFile, int64, error) {
	name := filepath.FromSlash(rel)
	if !fs.ValidPath(rel) || !filepath.IsLocal(name) {
		return nil, 0, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	return root.open(name)
}

var errFileGrew = errors.New("source file grew while reading")

// Probe one byte past the advertised size. A concurrent append must not
// turn a small read into an unbounded allocation or a partial search.
func readSourceBytes(f io.ReaderAt, size int64, buf *bytes.Buffer) ([]byte, error) {
	if size < 0 || size >= math.MaxInt {
		return nil, io.ErrShortBuffer
	}
	buf.Reset()
	var data []byte
	if size <= 1<<20 {
		buf.Grow(int(size) + 1)
		data = buf.AvailableBuffer()[:int(size)+1]
		n, err := f.ReadAt(data, 0)
		if err != nil && err != io.EOF {
			return nil, err
		}
		data = data[:n]
	} else {
		// Avoid allocating a large or sparse file's advertised size up front.
		if _, err := buf.ReadFrom(io.NewSectionReader(f, 0, size+1)); err != nil {
			return nil, err
		}
		data = buf.Bytes()
	}
	switch {
	case int64(len(data)) < size:
		return nil, io.ErrUnexpectedEOF
	case int64(len(data)) > size:
		return nil, errFileGrew
	}
	return data, nil
}
