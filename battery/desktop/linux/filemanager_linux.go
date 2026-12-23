//go:build linux && (amd64 || arm64)

package linux

import (
	"context"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

// fileManagerInterface is the bus service file managers offer; the bus
// starts the file manager when it is not running, which the timeout covers.
const (
	fileManagerInterface = "org.freedesktop.FileManager1"
	fileManagerPath      = "/org/freedesktop/FileManager1"
	fileManagerTimeout   = 15 * time.Second
)

func (s *linuxShell) FileManager() desktop.FileManager { return s }

func (s *linuxShell) Reveal(ctx context.Context, path string) error {
	path, err := desktop.CheckFileManagerPath(path, false)
	if err != nil {
		return err
	}
	return s.showInFileManager(ctx, "ShowItems", path, filepath.Dir(path))
}

func (s *linuxShell) ShowFolder(ctx context.Context, path string) error {
	path, err := desktop.CheckFileManagerPath(path, true)
	if err != nil {
		return err
	}
	return s.showInFileManager(ctx, "ShowFolders", path, path)
}

// showInFileManager calls the FileManager1 method with path, and opens
// folder with the desktop's default folder app when no service answers.
func (s *linuxShell) showInFileManager(ctx context.Context, method, path, folder string) error {
	ctx = capsContext(ctx)
	if ctx.Err() != nil {
		return desktop.ErrCancelled
	}
	if err := loadTrayGIO(); err != nil {
		return desktop.ErrUnsupported
	}
	op := newCapsOperation(s, false, false)
	go func() {
		defer capsOperations.Delete(op.id)
		cancel := trayCall("g_cancellable_new")
		defer trayCall("g_object_unref", cancel)
		cancelled := make(chan struct{})
		stop := context.AfterFunc(ctx, func() { trayCall("g_cancellable_cancel", cancel); close(cancelled) })
		err := callFileManager(method, path, cancel)
		if err != nil && ctx.Err() == nil {
			err = openDefaultFolderApp(folder)
		}
		if !stop() {
			<-cancelled
		}
		op.publish(capsResult{err: err})
	}()
	return s.waitCaps(ctx, op).err
}

func callFileManager(method, path string, cancel uintptr) error {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if !validActivationAddress(address) {
		return errors.New("desktop/linux: no local session bus")
	}
	connection, err := dialSessionBus(address, cancel)
	if err != nil {
		return err
	}
	defer trayCall("g_object_unref", connection)
	defer trayCall("g_dbus_connection_close", connection, 0, 0, 0)
	reply, err := busMethod{
		destination: fileManagerInterface, path: fileManagerPath, iface: fileManagerInterface, method: method,
		resultType: "()", flags: busAutoStart, timeout: fileManagerTimeout,
	}.call(connection, cancel, trayTuple(trayArray("s", trayString(fileURI(path))), trayString("")))
	if err != nil {
		return err
	}
	trayUnref(reply)
	return nil
}

func openDefaultFolderApp(folder string) error {
	uri, p := activationCString(fileURI(folder))
	var nativeError uintptr
	launched := trayCall("g_app_info_launch_default_for_uri", p, 0, uintptr(unsafe.Pointer(&nativeError))) & 0xff
	runtime.KeepAlive(uri)
	if nativeError != 0 {
		trayCall("g_error_free", nativeError)
	}
	if launched == 0 {
		return &desktop.Error{Code: desktop.CodeUnsupported, Message: "this desktop has no file manager"}
	}
	return nil
}

func fileURI(path string) string { return (&url.URL{Scheme: "file", Path: path}).String() }
