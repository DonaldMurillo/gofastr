//go:build linux && (amd64 || arm64)

package linux

import (
	"errors"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

const trayPath = "/StatusNotifierItem"
const trayMenuPath = "/StatusNotifierItem/Menu"
const trayMenuInterface = "com.canonical.dbusmenu"

var trayInterfaces = []string{"org.kde.StatusNotifierItem", "org.freedesktop.StatusNotifierItem"}

type trayAction struct {
	plan desktop.MenuItemPlan
	id   string
}
type trayBroker struct {
	model                 *trayModel
	mu                    sync.Mutex
	title                 string
	cancel                uintptr // protected by mu, alive until watcher exited
	context               uintptr // protected by mu, zero once the broker thread let go of it
	connection            uintptr // immutable after ready, owned by broker thread
	registrations         []uint32
	subscriptions         []uint32
	uniqueName            string
	available             atomic.Bool
	stopping              atomic.Bool
	stop, done, watchDone chan struct{}
	initialProbe          chan struct{}
	ready                 chan error
	updates, recovery     chan struct{}
	changed               chan struct{} // a watcher signal asks for an early probe
	show, quit            chan struct{}
	actions               chan trayAction
	onAction              func(trayAction)
	onLost                func() bool
	closeOnce             sync.Once
	panicLogged           atomic.Bool
}

func newTrayBroker(model *trayModel, onAction func(trayAction), onLost func() bool) *trayBroker {
	return &trayBroker{model: model, title: model.title, stop: make(chan struct{}), done: make(chan struct{}), watchDone: make(chan struct{}), initialProbe: make(chan struct{}), ready: make(chan error, 1), updates: make(chan struct{}, 1), recovery: make(chan struct{}, 1), changed: make(chan struct{}, 1), show: make(chan struct{}, 1), quit: make(chan struct{}, 1), actions: make(chan trayAction, 16), onAction: onAction, onLost: onLost}
}

func (b *trayBroker) start() error {
	if err := loadTrayGIO(); err != nil {
		return err
	}
	go b.run()
	if err := <-b.ready; err != nil {
		return err
	}
	go b.deliver()
	// Battery's ready callback immediately sets the configured title. Allow
	// the first bounded proof to finish while the private context keeps serving
	// watcher introspection, avoiding a false "no host" during normal startup.
	// A stalled peer never makes startup indefinite or enables hiding early.
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-b.initialProbe:
	case <-b.done:
	case <-timer.C:
	}
	return nil
}
func (b *trayBroker) setAvailable(available bool) {
	if b.stopping.Load() {
		available = false
	}
	if b.available.Swap(available) && !available {
		select {
		case b.recovery <- struct{}{}:
		default:
		}
	}
}
func (b *trayBroker) enqueue(action trayAction) bool {
	if b.stopping.Load() {
		return false
	}
	var urgent chan struct{}
	switch action.plan.Role {
	case desktop.RoleShow:
		urgent = b.show
	case desktop.RoleQuit:
		urgent = b.quit
	}
	if urgent != nil {
		select {
		case urgent <- struct{}{}:
		default: // Coalesce repeated recovery/shutdown requests.
		}
		return true
	}
	select {
	case b.actions <- action:
		return true
	default:
		return false
	}
}
func (b *trayBroker) deliver() {
	// A blocked application handler occupies only this one worker. Recovery,
	// Show and Quit have separate bounded lanes and never wait behind it.
	go b.deliverRecoveryLoop()
	go b.deliverQuitLoop()
	for {
		select {
		case <-b.stop:
			return
		case action := <-b.actions:
			select {
			case <-b.stop:
				return
			default:
			}
			if b.onAction != nil {
				b.deliverAction(action)
			}
		}
	}
}

func (b *trayBroker) deliverQuitLoop() {
	for {
		select {
		case <-b.stop:
			return
		case <-b.quit:
			if b.stopping.Load() {
				return
			}
			if b.onAction != nil {
				b.deliverAction(trayAction{plan: desktop.MenuItemPlan{Role: desktop.RoleQuit}})
			}
		}
	}
}

func (b *trayBroker) deliverRecoveryLoop() {
	pendingRecovery := false
	for {
		select {
		case <-b.stop:
			return
		default:
		}
		if pendingRecovery {
			if b.onLost == nil || b.deliverRecovery() {
				pendingRecovery = false
			} else {
				select {
				case <-b.stop:
					return
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
		}
		select {
		case <-b.stop:
			return
		case <-b.recovery:
			pendingRecovery = true
		case <-b.show:
			if b.stopping.Load() {
				return
			}
			if b.onAction != nil {
				b.deliverAction(trayAction{plan: desktop.MenuItemPlan{Role: desktop.RoleShow}})
			}
		}
	}
}

func (b *trayBroker) logCallbackPanic(value any) {
	if b.panicLogged.CompareAndSwap(false, true) {
		slog.Default().Error("desktop/linux: tray callback panicked", "panic", textsafe.Recovered(value))
	}
}
func (b *trayBroker) deliverAction(action trayAction) {
	defer func() {
		if value := recover(); value != nil {
			b.logCallbackPanic(value)
		}
	}()
	b.onAction(action)
}
func (b *trayBroker) deliverRecovery() (done bool) {
	defer func() {
		if value := recover(); value != nil {
			b.logCallbackPanic(value)
			done = false
		}
	}()
	return b.onLost()
}

func (b *trayBroker) setTitle(title string) error {
	if !validTrayText(title) {
		return errors.New("desktop/linux: invalid tray title")
	}
	if b.stopping.Load() {
		return errStopped()
	}
	b.mu.Lock()
	b.title = title
	b.mu.Unlock()
	select {
	case b.updates <- struct{}{}:
	default:
	}
	b.wake()
	if !b.available.Load() {
		return &desktop.Error{Code: desktop.CodeUnsupported, Message: "no registered Linux status notifier host is available; the window remains visible"}
	}
	return nil
}
func (b *trayBroker) close() {
	b.closeOnce.Do(func() {
		b.stopping.Store(true)
		b.setAvailable(false)
		close(b.stop)
		b.mu.Lock()
		if b.cancel != 0 {
			trayCall("g_cancellable_cancel", b.cancel)
		}
		b.mu.Unlock()
		b.wake()
		<-b.done
	})
}

func (b *trayBroker) wake() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.context != 0 {
		trayCall("g_main_context_wakeup", b.context)
	}
}

func (b *trayBroker) run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(b.done)
	ctx := trayCall("g_main_context_new")
	trayCall("g_main_context_push_thread_default", ctx)
	defer trayCall("g_main_context_unref", ctx)
	b.mu.Lock()
	b.context = ctx
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		b.context = 0
		b.mu.Unlock()
	}()
	defer trayCall("g_main_context_pop_thread_default", ctx)
	if err := b.connect(); err != nil {
		b.ready <- err
		return
	}
	defer b.cleanup(ctx)
	if err := b.register(); err != nil {
		b.ready <- err
		return
	}
	b.subscribe()
	go b.watch()
	b.ready <- nil
	b.serve(ctx)
	b.mu.Lock()
	if b.cancel != 0 {
		trayCall("g_cancellable_cancel", b.cancel)
	}
	b.mu.Unlock()
	<-b.watchDone
}

func (b *trayBroker) register() error {
	endpoints := []struct{ path, xml, iface string }{}
	for _, iface := range trayInterfaces {
		endpoints = append(endpoints, struct{ path, xml, iface string }{trayPath, trayItemXML(iface), iface})
	}
	endpoints = append(endpoints, struct{ path, xml, iface string }{trayMenuPath, trayMenuXML, trayMenuInterface})
	for _, e := range endpoints {
		reg, err := registerTrayEndpoint(b.connection, e.path, e.xml, e.iface, b)
		if err != nil {
			return err
		}
		b.registrations = append(b.registrations, reg)
	}
	return nil
}

// serve answers the bus until the broker stops or the bus goes away.
func (b *trayBroker) serve(ctx uintptr) {
	for !b.stopping.Load() {
		if trayCall("g_dbus_connection_is_closed", b.connection) != 0 {
			b.setAvailable(false)
			return
		}
		trayCall("g_main_context_iteration", ctx, 1)
		select {
		case <-b.updates:
			b.emitTitle()
		default:
		}
	}
}

func (b *trayBroker) emitTitle() {
	for _, iface := range trayInterfaces {
		b.emit(iface, "NewTitle")
		b.emit(iface, "NewToolTip")
	}
}

func (b *trayBroker) connect() error {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if !validActivationAddress(address) {
		return errors.New("desktop/linux: tray requires an existing local Unix session bus; window stays visible")
	}
	b.mu.Lock()
	b.cancel = trayCall("g_cancellable_new")
	cancel := b.cancel
	b.mu.Unlock()
	connection, err := dialSessionBus(address, cancel)
	if err != nil {
		b.mu.Lock()
		trayCall("g_object_unref", b.cancel)
		b.cancel = 0
		b.mu.Unlock()
		return err
	}
	b.connection = connection
	b.uniqueName, _ = readBoundedString(trayCall("g_dbus_connection_get_unique_name", b.connection), 256)
	return nil
}

func (b *trayBroker) flush() {
	cancel := trayCall("g_cancellable_new")
	defer trayCall("g_object_unref", cancel)
	finished := make(chan struct{})
	timer := time.AfterFunc(time.Second, func() { trayCall("g_cancellable_cancel", cancel); close(finished) })
	trayCall("g_dbus_connection_flush_sync", b.connection, cancel, 0)
	if !timer.Stop() {
		<-finished
	}
}

func (b *trayBroker) cleanup(ctx uintptr) {
	b.setAvailable(false)
	trayWatchers.Delete(b.connection)
	for _, id := range b.subscriptions {
		trayCall("g_dbus_connection_signal_unsubscribe", b.connection, uintptr(id))
	}
	for _, id := range b.registrations {
		trayCall("g_dbus_connection_unregister_object", b.connection, uintptr(id))
	}
	if b.connection != 0 {
		if trayCall("g_dbus_connection_is_closed", b.connection) == 0 {
			b.flush()
			trayCall("g_dbus_connection_close", b.connection, 0, 0, 0)
		}
		trayCall("g_object_unref", b.connection)
	}
	b.mu.Lock()
	if b.cancel != 0 {
		trayCall("g_object_unref", b.cancel)
		b.cancel = 0
	}
	b.mu.Unlock()
	for trayCall("g_main_context_pending", ctx) != 0 {
		trayCall("g_main_context_iteration", ctx, 0)
	}
}

const (
	trayProbeGap   = 300 * time.Millisecond // least time between two probes
	trayProbeEvery = 2 * time.Second        // a host may leave without a signal
)

var trayWatcherNames = []string{"org.kde.StatusNotifierWatcher", "org.freedesktop.StatusNotifierWatcher"}

var trayWatchers sync.Map // GDBusConnection pointer -> *trayBroker

var trayChangedCallback = ffi.NewCallbackAnyThread(func(a *ffi.Args) uintptr {
	if v, ok := trayWatchers.Load(a.Int[0]); ok {
		select {
		case v.(*trayBroker).changed <- struct{}{}:
		default:
		}
	}
	return 0
})

func (b *trayBroker) subscribe() {
	trayWatchers.Store(b.connection, b)
	add := func(sender, iface, member, path, arg0 string) {
		var keep [][]byte
		var args [5]uintptr
		for i, s := range []string{sender, iface, member, path, arg0} {
			if s != "" {
				bytes, p := activationCString(s)
				keep, args[i] = append(keep, bytes), p
			}
		}
		id := trayCall("g_dbus_connection_signal_subscribe", b.connection, args[0], args[1], args[2], args[3], args[4], 0, trayChangedCallback, 0, 0)
		runtime.KeepAlive(keep)
		b.subscriptions = append(b.subscriptions, uint32(id))
	}
	for _, watcher := range trayWatcherNames {
		add("org.freedesktop.DBus", "org.freedesktop.DBus", "NameOwnerChanged", "/org/freedesktop/DBus", watcher)
		add("", watcher, "", "/StatusNotifierWatcher", "")
	}
}

// Outgoing synchronous queries live on a separate goroutine. The broker's
// context keeps serving property queries while the watcher registers this item.
// No shared GIO connection or automatic bus activation is used.
func (b *trayBroker) watch() {
	defer close(b.watchDone)
	settled := sync.OnceFunc(func() { close(b.initialProbe) })
	defer settled()
	initial, registered := true, ""
	for attempt := 1; ; attempt++ {
		if b.stopping.Load() || trayCall("g_dbus_connection_is_closed", b.connection) != 0 {
			b.setAvailable(false)
			return
		}
		var found bool
		found, registered = b.probe(registered)
		// Registration may populate the list asynchronously. Give it a short
		// bounded settling window, but never infer recoverability from an ACK.
		if !found || b.available.Load() || attempt >= 4 {
			initial = false
			settled()
		}
		if !b.waitToProbe(initial) {
			return
		}
	}
}

// probe asks the first watcher on the bus about this item. registered names
// the watcher generation that holds it, or is empty.
func (b *trayBroker) probe(registered string) (found bool, now string) {
	for _, watcher := range trayWatcherNames {
		if owner := b.owner(watcher); owner != "" {
			return true, b.probeWatcher(watcher, owner, registered)
		}
	}
	b.setAvailable(false)
	return false, ""
}

func (b *trayBroker) probeWatcher(watcher, owner, registered string) string {
	identity := watcher + owner
	if registered != identity {
		b.setAvailable(false)
		// Both variants accept a bus service name with the standard object
		// path. Do not acquire another name or depend on KDE's path extension.
		reply, err := b.call(owner, "/StatusNotifierWatcher", watcher, "RegisterStatusNotifierItem", trayTuple(trayString(b.uniqueName)), "()")
		trayUnref(reply)
		if err != nil {
			return ""
		}
	}
	live := b.hostLive(owner, watcher)
	member := b.registeredItem(owner, watcher)
	// Bind the proof to this exact watcher generation. A stale reply may
	// never resurrect recovery after the well-known owner was replaced.
	b.setAvailable(live && member && b.owner(watcher) == owner)
	if !member {
		// A watcher may forget this item without losing its owner/host.
		// Retain the reveal request even if re-registration soon succeeds.
		return ""
	}
	return identity
}

func (b *trayBroker) hostLive(owner, watcher string) bool {
	reply, err := b.call(owner, "/StatusNotifierWatcher", "org.freedesktop.DBus.Properties", "Get", trayTuple(trayString(watcher), trayString("IsStatusNotifierHostRegistered")), "(v)")
	if err != nil {
		return false
	}
	defer trayUnref(reply)
	outer := trayChild(reply, 0)
	defer trayUnref(outer)
	value := trayCall("g_variant_get_variant", outer)
	defer trayUnref(value)
	typ := trayType("b")
	defer trayCall("g_variant_type_free", typ)
	return trayCall("g_variant_is_of_type", value, typ) != 0 && trayCall("g_variant_get_boolean", value) != 0
}

func (b *trayBroker) waitToProbe(soon bool) bool {
	select {
	case <-b.stop:
		return false
	case <-time.After(trayProbeGap):
	}
	if soon {
		return true
	}
	timer := time.NewTimer(trayProbeEvery - trayProbeGap)
	defer timer.Stop()
	select {
	case <-b.stop:
		return false
	case <-b.changed:
	case <-timer.C:
	}
	return true
}

func (b *trayBroker) registeredItem(owner, watcher string) bool {
	reply, err := b.call(owner, "/StatusNotifierWatcher", "org.freedesktop.DBus.Properties", "Get", trayTuple(trayString(watcher), trayString("RegisteredStatusNotifierItems")), "(v)")
	if err != nil {
		return false
	}
	defer trayUnref(reply)
	if trayCall("g_variant_get_size", reply) > 64*1024 {
		return false
	}
	outer := trayChild(reply, 0)
	defer trayUnref(outer)
	items := trayCall("g_variant_get_variant", outer)
	defer trayUnref(items)
	typ := trayType("as")
	defer trayCall("g_variant_type_free", typ)
	if trayCall("g_variant_is_of_type", items, typ) == 0 || trayCall("g_variant_n_children", items) > 1024 {
		return false
	}
	for index := 0; index < int(trayCall("g_variant_n_children", items)); index++ {
		item := trayChild(items, index)
		name, ok := trayReadString(item, 512)
		trayUnref(item)
		if !ok {
			return false
		}
		if trayItemIs(watcher, name, b.uniqueName) {
			return true
		}
	}
	return false
}

func trayItemIs(watcher, entry, uniqueName string) bool {
	if watcher != "org.kde.StatusNotifierWatcher" {
		return entry == uniqueName
	}
	return entry == uniqueName+trayPath || entry == uniqueName+"@"+trayPath
}

func (b *trayBroker) owner(name string) string {
	r, err := b.call("org.freedesktop.DBus", "/org/freedesktop/DBus", "org.freedesktop.DBus", "GetNameOwner", trayTuple(trayString(name)), "(s)")
	if err != nil {
		return ""
	}
	defer trayUnref(r)
	v := trayChild(r, 0)
	defer trayUnref(v)
	s, ok := trayReadString(v, 255)
	if !ok {
		return ""
	}
	return s
}

// call takes a floating parameters tuple and returns an owned reply.
func (b *trayBroker) call(destination, path, iface, method string, parameters uintptr, resultType string) (uintptr, error) {
	return busMethod{
		destination: destination, path: path, iface: iface, method: method,
		resultType: resultType, flags: busNoAutoStart, timeout: 750 * time.Millisecond,
	}.call(b.connection, b.cancel, parameters)
}

func (b *trayBroker) emit(iface, signal string) {
	p, pp := activationCString(trayPath)
	i, ip := activationCString(iface)
	s, sp := activationCString(signal)
	trayCall("g_dbus_connection_emit_signal", b.connection, 0, pp, ip, sp, 0, 0)
	runtime.KeepAlive(p)
	runtime.KeepAlive(i)
	runtime.KeepAlive(s)
}
