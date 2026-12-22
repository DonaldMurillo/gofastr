package devbrowser

import "io/fs"

func ownedByUser(fs.FileInfo) bool { return true }
