package atomicfile

// SyncDir does nothing on Windows.
func SyncDir(string) error { return nil }
