//go:build windows

package log

import (
	"path/filepath"
	"testing"

	"golang.org/x/sys/windows"
)

func requirePOSIXFileModes(t *testing.T) {
	t.Helper()
	t.Skip("POSIX permission bits are not portable on Windows")
}

func TestFileSinkWindowsACLsAreOwnerOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "server.log")
	sink, err := FileSink(path, FileOpts{})
	mustNoErr(t, err)
	defer sink.Close()
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	mustNoErr(t, err)
	control, _, err := sd.Control()
	mustNoErr(t, err)
	mustIf(t, control&windows.SE_DACL_PROTECTED == 0, "log DACL is inheritable; control %#x", control)
	acl, _, err := sd.DACL()
	mustIf(t, err != nil || acl == nil || acl.AceCount != 1, "log DACL unexpected ACEs: acl=%#v err=%v", acl, err)
}
