// Package filelock takes an exclusive OS lock on an open file, released
// when the file closes or the process exits. Darwin, Linux and the BSDs
// use flock; Windows uses LockFileEx. On other systems both entry points
// return an error wrapping errors.ErrUnsupported, and TryLock returns false.
package filelock
