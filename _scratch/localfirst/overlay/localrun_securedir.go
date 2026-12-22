//go:build js

package localrun

import (
	"errors"
	"os"
)

const openRecordFlags = os.O_RDONLY

var errNoDirs = errors.New("localrun: not supported in a browser")

func checkDir(string) (os.FileInfo, error) { return nil, errNoDirs }

func ownFile(*os.File, os.FileInfo) bool { return false }

func secureOpened(*os.Root, os.FileInfo, string) error { return errNoDirs }
