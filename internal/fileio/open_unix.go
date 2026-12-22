//go:build unix

package fileio

import "golang.org/x/sys/unix"

// readFlags prevents blocking when a file changes into a FIFO after Lstat.
const readFlags = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOFOLLOW | unix.O_NOCTTY
