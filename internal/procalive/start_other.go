//go:build !linux && !darwin && !windows

package procalive

func startTime(int) uint64 { return 0 }

func zombie(int) bool { return false }
