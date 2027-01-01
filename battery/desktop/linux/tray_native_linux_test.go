//go:build linux && (amd64 || arm64)

package linux

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

const trayWatcherXML = `<node><interface name="org.kde.StatusNotifierWatcher">
<method name="RegisterStatusNotifierItem"><arg type="s" direction="in"/></method>
<property name="IsStatusNotifierHostRegistered" type="b" access="read"/>
<property name="RegisteredStatusNotifierItems" type="as" access="read"/>
</interface></node>`

type trayTestWatcher struct {
	host          atomic.Bool
	registrations atomic.Int32
	service       atomic.Value // registered unique bus name for freedesktop
	iface         string
	broker        *trayBroker
	registered    atomic.Bool
	retain        atomic.Bool
	gnome         atomic.Bool  // list items the way GNOME's AppIndicator extension does
	reads         atomic.Int32 // property queries answered
}

func (w *trayTestWatcher) property(_, name string) uintptr {
	w.reads.Add(1)
	if name == "IsStatusNotifierHostRegistered" {
		return trayBool(w.host.Load())
	}
	if name == "RegisteredStatusNotifierItems" {
		if service, ok := w.service.Load().(string); ok && w.registered.Load() {
			if w.gnome.Load() {
				service += "@" + trayPath
			} else if w.iface == "org.kde.StatusNotifierWatcher" {
				service += trayPath
			}
			return trayArray("s", trayString(service))
		}
		return trayArray("s")
	}
	return 0
}
func (w *trayTestWatcher) method(_, name string, args uintptr) (uintptr, error) {
	if name != "RegisterStatusNotifierItem" {
		return 0, errors.New("unknown method")
	}
	service, ok := trayArgString(args, 0)
	if !ok || !strings.HasPrefix(service, ":") {
		return 0, errors.New("invalid item")
	}
	if w.iface == "org.freedesktop.StatusNotifierWatcher" {
		// A strict standard watcher receives a service, then queries the
		// standard object while registration is in flight. The item's private
		// context must keep dispatching; a synchronous-on-context broker hangs.
		reply, err := w.broker.call(service, trayPath, "org.freedesktop.DBus.Properties", "GetAll", trayTuple(trayString("org.freedesktop.StatusNotifierItem")), "(a{sv})")
		trayUnref(reply)
		if err != nil {
			return 0, err
		}
	}
	w.service.Store(service)
	w.registered.Store(w.retain.Load())
	w.registrations.Add(1)
	return 0, nil
}

func startTrayTestWatcher(t *testing.T, host bool) (*trayBroker, *trayTestWatcher) {
	return startTrayTestWatcherInterface(t, host, "org.kde.StatusNotifierWatcher")
}

func startTrayTestWatcherInterface(t *testing.T, host bool, iface string) (*trayBroker, *trayTestWatcher) {
	t.Helper()
	w := &trayTestWatcher{iface: iface}
	w.host.Store(host)
	w.retain.Store(true)
	b := newTrayBroker(&trayModel{}, nil, nil)
	w.broker = b
	if err := serveOnTestBus(b, "/StatusNotifierWatcher", strings.ReplaceAll(trayWatcherXML, "org.kde.StatusNotifierWatcher", iface), iface, w); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	return b, w
}
func trayTestWait(t *testing.T, description string, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(6 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + description)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// privateRuntimeEnv is the environment for a test-owned bus. Services the bus
// starts would otherwise write sockets and mounts into the live session's
// XDG_RUNTIME_DIR.
func privateRuntimeEnv(t *testing.T) []string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "run")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return append(os.Environ(), "XDG_RUNTIME_DIR="+dir, "GVFS_DISABLE_FUSE=1")
}

func startTrayTestBus(t *testing.T) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Second)
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, "dbus-daemon", "--session", "--nofork", "--print-address=1", "--nopidfile")
	fixtureHome := t.TempDir()
	command.Env = append(privateRuntimeEnv(t), "HOME="+fixtureHome, "XDG_DATA_HOME="+filepath.Join(fixtureHome, "data"), "XDG_CONFIG_HOME="+filepath.Join(fixtureHome, "config"))
	var daemonError bytes.Buffer
	command.Stderr = &daemonError
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = command.Process.Kill(); _ = command.Wait() })
	address, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		_ = command.Wait()
		t.Fatalf("private bus did not report an address: %v (%s)", err, daemonError.String())
	}
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", strings.TrimSpace(address))
	return command
}

// trayTestPeer calls the item the way a panel does, over the bus.
type trayTestPeer struct {
	t      *testing.T
	broker *trayBroker
	item   string
}

func (p trayTestPeer) call(path, iface, method string, args uintptr, reply string) uintptr {
	p.t.Helper()
	value, err := p.broker.call(p.item, path, iface, method, args, reply)
	if err != nil {
		p.t.Fatal(err)
	}
	return value
}

func (p trayTestPeer) property(iface, name string, use func(value uintptr)) {
	p.t.Helper()
	reply := p.call(trayPath, "org.freedesktop.DBus.Properties", "Get", trayTuple(trayString(iface), trayString(name)), "(v)")
	defer trayUnref(reply)
	outer := trayChild(reply, 0)
	defer trayUnref(outer)
	value := trayCall("g_variant_get_variant", outer)
	defer trayUnref(value)
	use(value)
}

func (p trayTestPeer) checkRecoveryRows() {
	p.t.Helper()
	reply := p.call(trayMenuPath, trayMenuInterface, "GetLayout", trayTuple(trayInt(0), trayInt(-1), trayArray("s")), "(u(ia{sv}av))")
	defer trayUnref(reply)
	layout := trayChild(reply, 1)
	defer trayUnref(layout)
	children := trayChild(layout, 2)
	defer trayUnref(children)
	if got := trayCall("g_variant_n_children", children); got != 2 {
		p.t.Fatalf("recovery rows=%d", got)
	}
}

func (p trayTestPeer) checkWindowIDTypes() {
	p.t.Helper()
	for iface, typ := range map[string]string{"org.kde.StatusNotifierItem": "i", "org.freedesktop.StatusNotifierItem": "u"} {
		p.property(iface, "WindowId", func(value uintptr) {
			want := trayType(typ)
			defer trayCall("g_variant_type_free", want)
			if trayCall("g_variant_is_of_type", value, want) == 0 {
				p.t.Fatal("WindowId ABI type mismatch for " + iface)
			}
		})
	}
}

func (p trayTestPeer) checkGroupProperties(all int) {
	p.t.Helper()
	for _, query := range []struct {
		ids  []uintptr
		want int
	}{{nil, all}, {[]uintptr{trayInt(1)}, 1}, {[]uintptr{trayInt(999)}, 0}} {
		reply := p.call(trayMenuPath, trayMenuInterface, "GetGroupProperties", trayTuple(trayArray("i", query.ids...), trayArray("s", trayString("label"))), "(a(ia{sv}))")
		rows := trayChild(reply, 0)
		got := int(trayCall("g_variant_n_children", rows))
		trayUnref(rows)
		trayUnref(reply)
		if got != query.want {
			p.t.Fatalf("group count=%d want%d", got, query.want)
		}
	}
}

func (p trayTestPeer) checkTitle(want string) {
	p.t.Helper()
	p.property(trayInterfaces[0], "Title", func(value uintptr) {
		if title, _ := trayReadString(value, trayTextLimit); title != want {
			p.t.Fatalf("title = %q, want %q", title, want)
		}
	})
}

func trayClick(id int32) uintptr {
	return trayTuple(trayInt(id), trayString("clicked"), trayCall("g_variant_new_variant", trayInt(0)), trayCall("g_variant_new_uint32", 0))
}

// checkClicks clicks Show and Quit, wants each delivered once in either order,
// and wants a click on the menu's root refused.
func (p trayTestPeer) checkClicks(actions <-chan trayAction) {
	p.t.Helper()
	for _, id := range []int32{1, 2} {
		trayUnref(p.call(trayMenuPath, trayMenuInterface, "Event", trayClick(id), "()"))
	}
	var roles []string
	for range 2 {
		select {
		case action := <-actions:
			roles = append(roles, string(action.plan.Role))
		case <-time.After(time.Second):
			p.t.Fatal("missing action")
		}
	}
	want := []string{string(desktop.RoleShow), string(desktop.RoleQuit)}
	slices.Sort(roles)
	slices.Sort(want)
	if !slices.Equal(roles, want) {
		p.t.Fatalf("recovery actions = %v, want %v", roles, want)
	}
	reply, err := p.broker.call(p.item, trayMenuPath, trayMenuInterface, "Event", trayClick(0), "()")
	trayUnref(reply)
	if err == nil {
		p.t.Fatal("root click accepted")
	}
}

func wantReveal(t *testing.T, lost <-chan struct{}, missing string) {
	t.Helper()
	select {
	case <-lost:
	case <-time.After(time.Second):
		t.Fatal(missing)
	}
}

// checkGNOMEItemName lists the item under GNOME's spelling. It is the same
// item, so the broker keeps it, and an idle tray leaves the bus alone between
// probes.
func checkGNOMEItemName(t *testing.T, b *trayBroker, host *trayTestWatcher) {
	t.Helper()
	host.gnome.Store(true)
	registrations, reads := host.registrations.Load(), host.reads.Load()
	time.Sleep(2*trayProbeEvery + trayProbeGap)
	if !b.available.Load() || host.registrations.Load() != registrations {
		t.Fatalf("GNOME item name not recognised: available=%v registrations=%d, want %d", b.available.Load(), host.registrations.Load(), registrations)
	}
	if got := host.reads.Load() - reads; got < 2 || got > 8 {
		t.Fatalf("%d property reads while idle, want two per %s", got, trayProbeEvery)
	}
}

// This test creates its OWN disposable bus. It never exports a watcher onto
// the developer's desktop session and does not claim visible icon rendering.
func TestNativeTray(t *testing.T) {
	if os.Getenv("GOFASTR_LINUX_TRAY") != "1" {
		t.Skip("set GOFASTR_LINUX_TRAY=1 for private-bus native tray contract tests")
	}
	if err := loadTrayGIO(); err != nil {
		t.Fatal(err)
	}
	command := startTrayTestBus(t)
	baseline := trayLiveClosures.Load()
	watcher, host := startTrayTestWatcher(t, false)
	model, err := newTrayModel(context.Background(), desktop.WindowConfig{AppID: "dev.gofastr.tray-test", Title: "Tray fixture", Tray: &desktop.Tray{Title: "Tray_test"}})
	if err != nil {
		t.Fatal(err)
	}
	actions := make(chan trayAction, 16)
	lost := make(chan struct{}, 4)
	b := newTrayBroker(model, func(action trayAction) { actions <- action }, func() bool { lost <- struct{}{}; return true })
	if err := b.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.close)
	trayTestWait(t, "watcher registration without host", func() bool { return host.registrations.Load() > 0 })
	if b.available.Load() {
		t.Fatal("watcher without host made close-to-tray safe")
	}
	host.host.Store(true)
	trayTestWait(t, "live host", b.available.Load)
	peer := trayTestPeer{t, watcher, b.uniqueName}
	// Real native property closure dispatch (five GValues), not a Go-only map.
	trayUnref(peer.call(trayPath, "org.freedesktop.DBus.Properties", "GetAll", trayTuple(trayString(trayInterfaces[0])), "(a{sv})"))
	peer.checkRecoveryRows()
	peer.checkWindowIDTypes()
	peer.checkGroupProperties(len(model.nodes))
	if err := b.setTitle("changed_title"); err != nil {
		t.Fatal(err)
	}
	peer.checkTitle("changed_title")
	peer.checkClicks(actions)
	host.host.Store(false)
	trayTestWait(t, "host loss", func() bool { return !b.available.Load() })
	wantReveal(t, lost, "host loss did not request reveal")
	host.host.Store(true)
	trayTestWait(t, "host return", b.available.Load)
	host.retain.Store(false)
	host.registered.Store(false)
	trayTestWait(t, "item removed with host still live", func() bool { return !b.available.Load() })
	wantReveal(t, lost, "same-host registration loss did not request reveal")
	host.retain.Store(true)
	trayTestWait(t, "item re-registration", b.available.Load)
	checkGNOMEItemName(t, b, host)
	watcher.close()
	trayTestWait(t, "watcher loss", func() bool { return !b.available.Load() })
	_, replacement := startTrayTestWatcherInterface(t, true, "org.freedesktop.StatusNotifierWatcher")
	trayTestWait(t, "watcher replacement", func() bool { return b.available.Load() && replacement.registrations.Load() > 0 })
	if replacement.service.Load() != b.uniqueName {
		t.Fatal("freedesktop watcher did not register and introspect the owned service")
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	trayTestWait(t, "bus death", func() bool { return !b.available.Load() })
	b.close()
	// The fake watcher owns two closures until its cleanup; the item owns six.
	trayTestWait(t, "item callback cleanup", func() bool { return trayLiveClosures.Load() <= baseline+2 })
	t.Log("private-bus SNI properties/menu/actions, no-host guard, loss/replacement, bus death and callback cleanup passed; no visual tray claim")
}
