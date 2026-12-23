//go:build darwin && (arm64 || amd64)

package macos

import (
	"context"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
)

func (s *darwinShell) FileManager() desktop.FileManager { return s }

func (s *darwinShell) Reveal(ctx context.Context, path string) error {
	return s.finder(ctx, path, false, func(ws objc.ID, name uintptr) bool {
		url := objc.Send(objc.Class("NSURL"), objc.Sel("fileURLWithPath:"), name)
		urls := objc.Send(objc.Class("NSArray"), objc.Sel("arrayWithObject:"), url)
		objc.Send(ws, objc.Sel("activateFileViewerSelectingURLs:"), urls)
		return true
	})
}

// ShowFolder roots a Finder window at the folder. It never uses openURL:,
// which launches a folder that is an .app bundle.
func (s *darwinShell) ShowFolder(ctx context.Context, path string) error {
	return s.finder(ctx, path, true, func(ws objc.ID, name uintptr) bool {
		return objc.SendBool(ws, objc.Sel("selectFile:inFileViewerRootedAtPath:"), 0, name)
	})
}

// finder checks path and runs show on the main thread with the shared
// workspace and the path as an NSString.
func (s *darwinShell) finder(ctx context.Context, path string, folder bool, show func(ws objc.ID, name uintptr) bool) error {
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
		shown = ws != 0 && show(ws, uintptr(objc.NSString(path)))
	})
	if err == nil && shown {
		return nil
	}
	if ctx.Err() != nil {
		return desktop.ErrCancelled
	}
	return &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
}
