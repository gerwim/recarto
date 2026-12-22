//go:build darwin || linux

package graph

import (
	"io"
	"io/fs"
	"os"
	"runtime"

	"golang.org/x/sys/unix"
)

// A single kernel path resolution for the whole relative path avoids
// opening every parent directory twice per hit in a deep source tree.
type nativeWorktree struct{ *os.File }

const sourceFlags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NONBLOCK | unix.O_NOCTTY

func openWorktree(dir string) (worktreeFiles, error) {
	root, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	// Older kernels and restricted Linux environments may lack openat2.
	// Choose the portable implementation once, before reading any sources.
	probe, err := openSourceAt(int(root.Fd()), ".")
	if err != nil {
		_ = root.Close()
		return openPortableWorktree(dir)
	}
	_ = unix.Close(probe)
	return nativeWorktree{root}, nil
}

func (root nativeWorktree) open(name string) (sourceFile, int64, error) {
	fd, err := openSourceAt(int(root.Fd()), name)
	runtime.KeepAlive(root)
	if err != nil {
		return nil, 0, &os.PathError{Op: "open", Path: name, Err: err}
	}
	var info unix.Stat_t
	err = unix.Fstat(fd, &info)
	if err == nil && info.Mode&unix.S_IFMT != unix.S_IFREG {
		err = fs.ErrInvalid
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, 0, &os.PathError{Op: "stat", Path: name, Err: err}
	}
	return regularFD(fd), info.Size, nil
}

// O_NONBLOCK prevents waiting for a writer on a named pipe. Once fstat
// confirms a regular file, read it directly without registering a
// nonblocking descriptor with the runtime network poller.
type regularFD int

func (fd regularFD) Close() error { return unix.Close(int(fd)) }

func (fd regularFD) ReadAt(p []byte, off int64) (int, error) {
	total := 0
	for total < len(p) {
		n, err := unix.Pread(int(fd), p[total:], off+int64(total))
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return total, err
		}
		if n == 0 {
			return total, io.EOF
		}
		total += n
	}
	return total, nil
}
