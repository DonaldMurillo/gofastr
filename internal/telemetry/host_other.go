//go:build !linux

package telemetry

func hostCPU() (busy, total uint64, ok bool) { return 0, 0, false }
func hostMem() (used, total int64)           { return 0, 0 }
func hostRSS() int64                         { return 0 }
