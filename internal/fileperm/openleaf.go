package fileperm

import (
	"errors"
	"io/fs"
	"os"
)

// ErrSymlinkLeaf is the error OpenNoFollow and OpenOwnerOnly return for a path whose last component is a symlink.
var ErrSymlinkLeaf = errors.New("refusing to open a symlinked file")

// OpenNoFollow is os.OpenFile refusing a symlinked leaf, with O_NOFOLLOW where the platform has it.
func OpenNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&fs.ModeSymlink != 0 {
		return nil, &fs.PathError{Op: "open", Path: path, Err: ErrSymlinkLeaf}
	}
	return openLeaf(path, flag, perm)
}

func openLeaf(path string, flag int, perm os.FileMode) (*os.File, error) {
	f, err := os.OpenFile(path, flag|noFollow, perm)
	if err != nil && noFollowRefused(err) {
		return nil, &fs.PathError{Op: "open", Path: path, Err: ErrSymlinkLeaf}
	}
	return f, err
}

// OpenOwnerOnly is OpenNoFollow for an owner-only file, tightening one it found looser before returning the handle.
func OpenOwnerOnly(path string, flag int) (*os.File, error) {
	f, err := OpenNoFollow(path, flag, 0o600)
	if err != nil {
		return nil, err
	}
	return restrictedHandle(f)
}
