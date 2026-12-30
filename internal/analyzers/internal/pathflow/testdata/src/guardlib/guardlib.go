// Package guardlib exports one symlink guard and one look-alike, so the
// importing fixture reads the guard through its fact.
package guardlib

import (
	"errors"
	"os"
)

func RefuseLink(p string) error {
	info, err := os.Lstat(p)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return errors.New("is a symlink")
	}
	return nil
}

func Exists(p string) error {
	_, err := os.Stat(p)
	return err
}
