//go:build darwin && (arm64 || amd64)

package macos

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

func (s *darwinShell) FileManager() desktop.FileManager { return s }

func (s *darwinShell) Reveal(ctx context.Context, path string) error {
	return s.finder(ctx, path, false, func(ws objc.ID, path string) bool {
		url := objc.Send(objc.Class("NSURL"), objc.Sel("fileURLWithPath:"), uintptr(objc.NSString(path)))
		urls := objc.Send(objc.Class("NSArray"), objc.Sel("arrayWithObject:"), url)
		objc.Send(ws, objc.Sel("activateFileViewerSelectingURLs:"), urls)
		return true
	})
}

// ShowFolder roots a Finder window at the folder. It never uses openURL:,
// which launches a folder that is an .app bundle.
func (s *darwinShell) ShowFolder(ctx context.Context, path string) error {
	return s.finder(ctx, path, true, func(ws objc.ID, path string) bool {
		file, root := folderSelection(path, isPackage(ws, path))
		return selectInFinder(ws, file, root)
	})
}

// isPackage reports whether Finder shows the folder as a single file, as it
// does an .app.
func isPackage(ws objc.ID, path string) bool {
	return objc.SendBool(ws, objc.Sel("isFilePackageAtPath:"), uintptr(objc.NSString(path)))
}

// folderSelection is the file to select and the folder to root the window at
// so that Finder shows folder's contents. Finder refuses to root a window at a
// package with nothing selected, so there it names something inside. A package
// with nothing visible inside is selected in the folder that holds it.
func folderSelection(folder string, isPackage bool) (file, root string) {
	if !isPackage {
		return "", folder
	}
	entries, _ := os.ReadDir(folder)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), ".") {
			return filepath.Join(folder, e.Name()), folder
		}
	}
	return folder, filepath.Dir(folder)
}

// selectInFinder selects file, or nothing when it is empty, in a Finder window
// rooted at root.
func selectInFinder(ws objc.ID, file, root string) bool {
	var selected uintptr
	if file != "" {
		selected = uintptr(objc.NSString(file))
	}
	return objc.SendBool(ws, objc.Sel("selectFile:inFileViewerRootedAtPath:"), selected, uintptr(objc.NSString(root)))
}

// finder checks path and runs show on the main thread with the shared
// workspace and the clean path.
func (s *darwinShell) finder(ctx context.Context, path string, folder bool, show func(ws objc.ID, path string) bool) error {
	if err := ctx.Err(); err != nil {
		return desktop.ErrCancelled
	}
	path, err := desktop.CheckFileManagerPath(path, folder)
	if err != nil {
		return err
	}
	shown := false
	err = s.onMain(func() {
		if ctx.Err() != nil {
			return
		}
		ws := objc.ID(objc.Send(objc.Class("NSWorkspace"), objc.Sel("sharedWorkspace")))
		shown = ws != 0 && show(ws, path)
	})
	if err == nil && shown {
		return nil
	}
	if ctx.Err() != nil {
		return desktop.ErrCancelled
	}
	return &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
}
