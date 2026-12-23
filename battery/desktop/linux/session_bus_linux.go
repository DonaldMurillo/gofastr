//go:build linux && (amd64 || arm64)

package linux

import (
	"runtime"
	"time"
	"unsafe"
)

const (
	busNoAutoStart = 1 // G_DBUS_CALL_FLAGS_NO_AUTO_START
	busAutoStart   = 0
)

// dialSessionBus opens a connection of our own to the session bus at address,
// never GIO's shared one, giving up after three seconds or once cancel fires.
func dialSessionBus(address string, cancel uintptr) (uintptr, error) {
	var nativeError uintptr
	addressBytes, p := activationCString(address)
	finished := make(chan struct{})
	timer := time.AfterFunc(3*time.Second, func() { trayCall("g_cancellable_cancel", cancel); close(finished) })
	connection := trayCall("g_dbus_connection_new_for_address_sync", p, 1|8, 0, cancel, uintptr(unsafe.Pointer(&nativeError)))
	if !timer.Stop() {
		<-finished
	}
	runtime.KeepAlive(addressBytes)
	if connection == 0 {
		return 0, trayNativeError("connect session bus", nativeError)
	}
	trayCall("g_dbus_connection_set_exit_on_close", connection, 0)
	return connection, nil
}

// busMethod names one method call and the reply type it must have.
type busMethod struct {
	destination, path, iface, method string
	resultType                       string
	flags                            uintptr
	timeout                          time.Duration
}

// call takes a floating parameters tuple and returns an owned reply.
func (m busMethod) call(connection, cancel, parameters uintptr) (uintptr, error) {
	trayCall("g_variant_ref_sink", parameters)
	defer trayUnref(parameters)
	d, dp := activationCString(m.destination)
	p, pp := activationCString(m.path)
	i, ip := activationCString(m.iface)
	n, np := activationCString(m.method)
	typ := trayType(m.resultType)
	defer trayCall("g_variant_type_free", typ)
	var nativeError uintptr
	r := trayCall("g_dbus_connection_call_sync", connection, dp, pp, ip, np, parameters, typ, m.flags, uintptr(m.timeout.Milliseconds()), cancel, uintptr(unsafe.Pointer(&nativeError)))
	runtime.KeepAlive(d)
	runtime.KeepAlive(p)
	runtime.KeepAlive(i)
	runtime.KeepAlive(n)
	if r == 0 {
		return 0, trayNativeError("session bus request", nativeError)
	}
	return r, nil
}
