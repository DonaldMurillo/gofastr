//go:build !windows

package devbrowser

import (
	"io/fs"
	"os"
	"syscall"
)

var userID = os.Geteuid

func ownedByUser(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == userID()
}
