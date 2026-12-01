// Package localseam holds upload.LocalStorage's test hooks, which battery/storage's tests set too.
package localseam

// AfterResolve, set only by a test, runs after a key resolves and before the first syscall on it.
var AfterResolve func(path string)

// AfterFoldCheck, set only by a test, runs inside CommitUnfolded after the fold check and before the commit.
var AfterFoldCheck func(key string)
