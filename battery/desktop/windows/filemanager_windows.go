//go:build windows && amd64

package windows

import (
	"context"
	"runtime"
	"syscall"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/win32"
)

const (
	seeMaskIDList  = 0x00000004
	seeMaskNoAsync = 0x00000100 // the calling thread ends without pumping messages
	seeMaskNoUI    = 0x00000400
	swShowNormal   = 1
)

// shellExecuteInfo is SHELLEXECUTEINFOW, 112 bytes on amd64.
type shellExecuteInfo struct {
	Size       uint32
	Mask       uint32
	Hwnd       uintptr
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	InstApp    uintptr
	IDList     uintptr
	Class      *uint16
	ClassKey   uintptr
	HotKey     uint32
	Monitor    uintptr
	Process    uintptr
}

var _ [112]byte = [unsafe.Sizeof(shellExecuteInfo{})]byte{}

func (s *winShell) FileManager() desktop.FileManager { return s }

func (s *winShell) Reveal(ctx context.Context, path string) error {
	return explorer(ctx, path, false, func(item uintptr) error {
		hr, _, _ := capShell.NewProc("SHOpenFolderAndSelectItems").Call(item, 0, 0, 0)
		if int32(hr) < 0 {
			return win32.HRESULTError(int32(hr))
		}
		return nil
	})
}

// ShowFolder hands Explorer the folder's item ID, never its path: given the
// path C:\app, ShellExecuteEx may start C:\app.exe instead.
func (s *winShell) ShowFolder(ctx context.Context, path string) error {
	return explorer(ctx, path, true, func(item uintptr) error {
		verb, err := win32.UTF16("explore")
		if err != nil {
			return err
		}
		info := shellExecuteInfo{Mask: seeMaskIDList | seeMaskNoAsync | seeMaskNoUI, Verb: verb, Show: swShowNormal, IDList: item}
		info.Size = uint32(unsafe.Sizeof(info))
		if ok, _, err := capShell.NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info))); ok == 0 {
			return err
		}
		return nil
	})
}

// explorer checks path and runs show with its item ID on a COM thread of its
// own, so a slow Explorer never holds the UI thread. A cancelled call returns
// at once and leaves that thread to finish.
func explorer(ctx context.Context, path string, folder bool, show func(item uintptr) error) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if ctx.Err() != nil {
		return desktop.ErrCancelled
	}
	path, err := desktop.CheckFileManagerPath(path, folder)
	if err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := win32.CoInitializeSTA(); err != nil {
			done <- err
			return
		}
		defer win32.CoUninitialize()
		done <- withItemID(path, show)
	}()
	select {
	case err := <-done:
		if err != nil {
			return &desktop.Error{Code: desktop.CodeInternal, Message: desktop.InternalErrorMsg}
		}
		return nil
	case <-ctx.Done():
		return desktop.ErrCancelled
	}
}

func withItemID(path string, fn func(item uintptr) error) error {
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	var item uintptr
	hr, _, _ := capShell.NewProc("SHParseDisplayName").Call(uintptr(unsafe.Pointer(name)), 0, uintptr(unsafe.Pointer(&item)), 0, 0)
	if int32(hr) < 0 {
		return win32.HRESULTError(int32(hr))
	}
	defer win32.CoTaskMemFree(item)
	return fn(item)
}
