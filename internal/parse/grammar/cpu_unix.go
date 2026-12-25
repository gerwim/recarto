//go:build linux || darwin

package grammar

import "golang.org/x/sys/unix"

func processMicros() uint64 {
	var t unix.Timespec
	if unix.ClockGettime(unix.CLOCK_PROCESS_CPUTIME_ID, &t) != nil {
		return 0
	}
	return uint64(t.Nano() / 1_000)
}
