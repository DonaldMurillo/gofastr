// Package localseam holds upload.LocalStorage's test hooks, which battery/storage's tests set too.
package localseam

// AfterResolve, set only by a test, runs after a key resolves and before the first syscall on it; BeforeReopen, also a test's, after a replaced base folder is seen and before it is opened.
var (
	AfterResolve func(path string)
	BeforeReopen func()
)

// AfterFoldCheck, set only by a test, runs inside CommitUnfolded after the fold check and before the commit.
var AfterFoldCheck func(key string)
