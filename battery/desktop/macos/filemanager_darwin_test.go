//go:build darwin && (arm64 || amd64) && !desktop_e2e

package macos

import (
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

// Finder refuses to root a window at an .app with nothing selected, so
// ShowFolder names something inside it. This opens no Finder window.
func TestShowFolderSelectsInsideAPackage(t *testing.T) {
	nativeCheck(t, "GOFASTR_TEST_SHOW_FOLDER", "folder selection")
}

func showFolderCheck() int {
	objc.OpenFrameworks()
	ws := objc.ID(objc.Send(objc.Class("NSWorkspace"), objc.Sel("sharedWorkspace")))
	dir, err := os.MkdirTemp("", "show-folder")
	if err != nil {
		fmt.Println(err)
		return 1
	}
	defer os.RemoveAll(dir)
	at := func(name string) string { return filepath.Join(dir, name) }
	for _, name := range []string{"plain/in.txt", "Tool.app/.hidden", "Tool.app/a-flagged.txt", "Tool.app/inside.txt", "Bare.app/.hidden", "Flagged.app/flagged.txt"} {
		if err := os.MkdirAll(filepath.Dir(at(name)), 0o700); err != nil {
			fmt.Println(err)
			return 1
		}
		if err := os.WriteFile(at(name), []byte("x"), 0o600); err != nil {
			fmt.Println(err)
			return 1
		}
	}
	for _, name := range []string{"Tool.app/a-flagged.txt", "Flagged.app/flagged.txt"} {
		if err := syscall.Chflags(at(name), ufHidden); err != nil {
			fmt.Println(err)
			return 1
		}
	}
	for _, tc := range []struct{ folder, file, root string }{
		{at("plain"), "", at("plain")},
		{at("Tool.app"), at("Tool.app/inside.txt"), at("Tool.app")},
		{at("Bare.app"), at("Bare.app"), dir},
		{at("Flagged.app"), at("Flagged.app"), dir},
	} {
		if file, root := folderSelection(tc.folder, isPackage(ws, tc.folder)); file != tc.file || root != tc.root {
			fmt.Printf("%s selects %q in %q, want %q in %q\n", tc.folder, file, root, tc.file, tc.root)
			return 1
		}
	}
	return 0
}
