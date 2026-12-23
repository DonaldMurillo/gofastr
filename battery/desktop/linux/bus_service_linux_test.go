//go:build linux && (amd64 || arm64)

package linux

import (
	"errors"
	"runtime"
	"time"
)

// serveOnTestBus exports endpoint at path and claims the name iface on the
// bus DBUS_SESSION_BUS_ADDRESS names, until b closes. It reuses the native
// GIO endpoint and connection machinery on a connection and main context of
// its own; no test exports a service on the user's desktop bus.
func serveOnTestBus(b *trayBroker, path, xml, iface string, endpoint trayEndpoint) error {
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(b.done)
		ctx := trayCall("g_main_context_new")
		trayCall("g_main_context_push_thread_default", ctx)
		defer trayCall("g_main_context_unref", ctx)
		defer trayCall("g_main_context_pop_thread_default", ctx)
		if err := b.connect(); err != nil {
			b.ready <- err
			return
		}
		defer b.cleanup(ctx)
		err := claimTestName(b, path, xml, iface, endpoint)
		b.ready <- err
		for err == nil && !b.stopping.Load() {
			for i := 0; i < 64 && trayCall("g_main_context_pending", ctx) != 0; i++ {
				trayCall("g_main_context_iteration", ctx, 0)
			}
			time.Sleep(time.Millisecond)
		}
	}()
	if err := <-b.ready; err != nil {
		b.close()
		return err
	}
	return nil
}

func claimTestName(b *trayBroker, path, xml, iface string, endpoint trayEndpoint) error {
	reg, err := registerTrayEndpoint(b.connection, path, xml, iface, endpoint)
	if err != nil {
		return err
	}
	b.registrations = append(b.registrations, reg)
	reply, err := b.call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "RequestName", trayTuple(trayString(iface), trayCall("g_variant_new_uint32", 4)), "(u)")
	if err != nil {
		return err
	}
	value := trayChild(reply, 0)
	owner := trayCall("g_variant_get_uint32", value)
	trayUnref(value)
	trayUnref(reply)
	if owner != 1 {
		return errors.New("test service name unavailable: " + iface)
	}
	return nil
}
