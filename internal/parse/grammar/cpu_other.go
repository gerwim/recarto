//go:build !linux && !darwin && !windows

package grammar

func processMicros() uint64 { return 0 }
