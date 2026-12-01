//go:build windows

package log

import "os"

func ownerUID(os.FileInfo) (int, bool) { return 0, false }
