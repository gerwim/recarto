//go:build darwin || linux

package graph

import (
	"bytes"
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

func (root nativeWorktree) read(name string, buf *bytes.Buffer) ([]byte, error) {
	fd, err := openSourceAt(int(root.Fd()), name)
	runtime.KeepAlive(root)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: name, Err: err}
	}
	defer func() { _ = unix.Close(fd) }()
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		return nil, &os.PathError{Op: "stat", Path: name, Err: err}
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, &os.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	b, err := readSourceBytes(regularFD(fd), info.Size, buf)
	if err != nil {
		return nil, &os.PathError{Op: "read", Path: name, Err: err}
	}
	return b, nil
}

// O_NONBLOCK prevents waiting for a writer on a named pipe. Once fstat
// confirms a regular file, read it directly without registering a
// nonblocking descriptor with the runtime network poller.
type regularFD int

func (fd regularFD) Read(p []byte) (int, error) {
	for {
		n, err := unix.Read(int(fd), p)
		if err == unix.EINTR {
			continue
		}
		if err != nil {
			return 0, err
		}
		if n == 0 && len(p) > 0 {
			return 0, io.EOF
		}
		return n, nil
	}
}
