//go:build linux && (amd64 || arm64)

package linux

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/gtk"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

var permissionCallback = ffi.NewCallback(func(a *ffi.Args) (handled uintptr) {
	webview, request := a.Int[0], a.Int[1]
	if call(gtk.Sym.GTypeCheckInstanceIsA, request, call(gtk.Sym.WebkitUserMediaPermissionRequestGetType))&0xff == 0 {
		return 0
	}
	defer func() {
		if v := recover(); v != nil {
			slog.Default().Error("desktop/linux: capture policy panicked", "panic", textsafe.Recovered(v))
			call(gtk.Sym.WebkitPermissionRequestDeny, request)
			handled = 1
		}
	}()
	var origin func(string) bool
	if s := toolkitOwner.Load(); s != nil {
		origin = s.cfg.AppOrigin
	}
	device := call(gtk.Sym.WebkitUserMediaPermissionIsForAudioDevice, request)&0xff != 0 ||
		call(gtk.Sym.WebkitUserMediaPermissionIsForVideoDevice, request)&0xff != 0
	page := capsGoString(call(gtk.Sym.WebkitWebViewGetURI, webview))
	if grantCapture(device, page, origin) {
		call(gtk.Sym.WebkitPermissionRequestAllow, request)
		return 1
	}
	slog.Default().Warn("desktop/linux: refused camera, microphone or screen capture", "host", desktop.NavigationHost(page))
	call(gtk.Sym.WebkitPermissionRequestDeny, request)
	return 1
})

func keepRunningWithoutBus() {
	// GIO would start a bus of its own for an empty address.
	if !validActivationAddress(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) {
		return
	}
	cancel := call(gtk.Sym.GCancellableNew)
	defer call(gtk.Sym.GObjectUnref, cancel)
	finished := make(chan struct{})
	timer := time.AfterFunc(3*time.Second, func() { call(gtk.Sym.GCancellableCancel, cancel); close(finished) })
	p := new(uintptr)
	var pin runtime.Pinner
	pin.Pin(p)
	defer pin.Unpin()
	// The reference is kept: dropping the last one would let GIO open a new
	// shared connection with the default restored.
	connection := call(gtk.Sym.GBusGetSync, 2 /* SESSION */, cancel, uintptr(unsafe.Pointer(p)))
	if !timer.Stop() {
		<-finished
	}
	if connection == 0 {
		slog.Default().Warn("desktop/linux: session bus unavailable", "error", takeGError(*p))
		return
	}
	call(gtk.Sym.GDBusConnectionSetExitOnClose, connection, 0)
}

const sandboxHelper, sandboxBusProxy = "/usr/bin/bwrap", "/usr/bin/xdg-dbus-proxy"

var sandboxRefusal = sync.OnceValue(func() string {
	for _, program := range []string{sandboxHelper, sandboxBusProxy} {
		if _, err := os.Stat(program); err != nil {
			return program + " is not installed"
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sandboxHelper, "--die-with-parent", "--unshare-user", "--unshare-pid", "--unshare-uts", "--unshare-net",
		"--ro-bind", "/", "/", "--proc", "/proc", "--dev", "/dev", "true")
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err == nil {
		return ""
	}
	if line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n"); line != "" {
		return line
	}
	return err.Error()
})

func sandboxWebContext(context uintptr) {
	if reason := sandboxRefusal(); reason != "" {
		slog.Default().Warn("desktop/linux: pages run without WebKit's sandbox; see the desktop docs", "reason", textsafe.ScrubControlBytes(reason))
		return
	}
	call(gtk.Sym.WebkitWebContextSetSandboxEnabled, context, 1)
}
