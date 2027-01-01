//go:build !linux

package fileperm

import "io/fs"

// OnlyOwnerWrites reports whether info's mode lets nobody but the owner
// write. Only Linux has private groups, see its version.
func OnlyOwnerWrites(_ string, info fs.FileInfo) bool { return info.Mode().Perm()&0o022 == 0 }
