package i

func inTest(box any) int64 {
	if u, ok := box.(uint64); ok {
		return int64(u)
	}
	return 0
}
