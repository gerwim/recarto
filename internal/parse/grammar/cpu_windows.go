package grammar

import "golang.org/x/sys/windows"

func processMicros() uint64 {
	var created, exit, user, kernel windows.Filetime
	if windows.GetProcessTimes(windows.CurrentProcess(), &created, &exit, &kernel, &user) != nil {
		return 0
	}
	// Process durations are expressed in 100 ns units.
	ticks := func(t windows.Filetime) uint64 { return uint64(t.HighDateTime)<<32 | uint64(t.LowDateTime) }
	return (ticks(kernel) + ticks(user)) / 10
}
