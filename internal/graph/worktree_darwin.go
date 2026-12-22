package graph

import "golang.org/x/sys/unix"

func openSourceAt(dir int, name string) (int, error) {
	return unix.Openat(dir, name, sourceFlags|unix.O_NOFOLLOW_ANY, 0)
}
