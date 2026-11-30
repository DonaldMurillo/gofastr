// Package lstatorder pins that an os.Lstat leaf check confines a leaf
// sink only when it dominates the sink: one that runs after the write,
// or in a branch the write does not share, checks nothing.
package lstatorder

import (
	"errors"
	"os"
	"path/filepath"
)

// purgeChecked Lstats the leaf before removing it: quiet.
func purgeChecked(root, name string) error {
	target := filepath.Join(root, name)
	fi, err := os.Lstat(target)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	if fi != nil && fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("symlink at target")
	}
	return os.Remove(target)
}

// purgeCheckedAfter Lstats the leaf only once it is gone.
func purgeCheckedAfter(root, name string) error {
	target := filepath.Join(root, name)
	if err := os.Remove(target); err != nil { // want `write under a root with lexical containment only`
		return err
	}
	fi, err := os.Lstat(target)
	if err == nil && fi.Mode()&os.ModeSymlink != 0 {
		return errors.New("symlink at target")
	}
	return nil
}

// purgeCheckedInBranch Lstats the leaf only when careful is set; the
// remove runs either way.
func purgeCheckedInBranch(root, name string, careful bool) error {
	target := filepath.Join(root, name)
	if careful {
		fi, err := os.Lstat(target)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("symlink at target")
		}
	}
	return os.Remove(target) // want `write under a root with lexical containment only`
}

// purgeCheckedInOtherBranch Lstats the leaf in the branch that does not
// remove it.
func purgeCheckedInOtherBranch(root, name string, dry bool) error {
	target := filepath.Join(root, name)
	if dry {
		fi, err := os.Lstat(target)
		if err == nil && fi.Mode()&os.ModeSymlink != 0 {
			return errors.New("symlink at target")
		}
		return nil
	} else {
		return os.Remove(target) // want `write under a root with lexical containment only`
	}
}
