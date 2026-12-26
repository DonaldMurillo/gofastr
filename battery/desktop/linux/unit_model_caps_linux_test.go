//go:build linux && (amd64 || arm64)

package linux

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/ffi"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/gtk"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/windowtest"
)

// --- Test bus service helper (shared by native D-Bus tests) ---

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

// --- Window closed & callback recovery ---

func TestClosedWindowRefusesMutations(t *testing.T) {
	window := &linuxWindow{shell: New().(*linuxShell), id: "closed", title: "Original", handle: 42, webview: 43}
	window.closed.Store(true)
	windowtest.Closed(t, window)
}

func TestMenuCallbackPanicIsContained(t *testing.T) {
	panicked := make(chan struct{})
	deliverOnGoroutine(func() { defer close(panicked); panic("host menu handler") })
	<-panicked
	next := make(chan struct{})
	deliverOnGoroutine(func() { close(next) })
	select {
	case <-next:
	case <-time.After(5 * time.Second):
		t.Fatal("callback after panicking one never ran")
	}
}

// --- Capabilities unit tests ---

func TestCapabilitiesCancelledBeforeNativeCalls(t *testing.T) {
	s := New().(*linuxShell)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, err := range map[string]error{
		"Prompt": func() error { _, e := s.Prompt(ctx, desktop.PermissionRequest{}); return e }(),
		"Read":   func() error { _, e := s.ReadText(ctx); return e }(),
		"Write":  s.WriteText(ctx, "text"),
		"Open":   func() error { _, e := s.OpenFile(ctx, desktop.OpenOptions{}); return e }(),
		"Save":   func() error { _, e := s.SaveFile(ctx, desktop.SaveOptions{}); return e }(),
		"Folder": func() error { _, e := s.OpenFolder(ctx); return e }(),
		"Show":   s.Show(ctx, desktop.Notification{}),
	} {
		if !errors.Is(err, desktop.ErrCancelled) {
			t.Fatalf("%s: %v, want ErrCancelled", name, err)
		}
	}
}

func TestCapabilityInvalidInputBeforeNativeCalls(t *testing.T) {
	s := New().(*linuxShell)
	check := func(err error) {
		t.Helper()
		var e *desktop.Error
		if !errors.As(err, &e) || e.Code != desktop.CodeInvalidInput {
			t.Fatalf("want invalid_input, got %v", err)
		}
	}
	check(s.WriteText(nil, "has\x00nul"))
	check(s.WriteText(nil, string([]byte{0xff})))
	_, err := s.SaveFile(nil, desktop.SaveOptions{DefaultName: "dir/file.txt"})
	check(err)
	_, err = s.OpenFile(nil, desktop.OpenOptions{Filters: []desktop.FileFilter{{Extensions: []string{"a?"}}}})
	check(err)
	_, err = s.Prompt(nil, desktop.PermissionRequest{Description: "bad\x00text"})
	check(err)
	check(s.Show(nil, desktop.Notification{Body: "bad\x00body"}))
	check(s.ClickPrompt("anything"))
}

func TestScriptedPermissionsFailClosed(t *testing.T) {
	s := New().(*linuxShell)
	s.ScriptPrompts(desktop.DecisionAllow, desktop.DecisionAllowOnce, desktop.DecisionDeny, desktop.Decision(500))
	for _, want := range []desktop.Decision{desktop.DecisionAllow, desktop.DecisionAllowOnce, desktop.DecisionDeny, desktop.DecisionDeny} {
		if got, err := s.Prompt(nil, desktop.PermissionRequest{}); err != nil || got != want {
			t.Fatalf("decision = %v, %v; want %v", got, err, want)
		}
	}
	for resp, want := range map[int32]desktop.Decision{
		capsResponseAllow: desktop.DecisionAllow, capsResponseOnce: desktop.DecisionAllowOnce,
		capsResponseDeny: desktop.DecisionDeny, -4: desktop.DecisionDeny, 0: desktop.DecisionDeny, 900: desktop.DecisionDeny,
	} {
		if got := capsDecision(resp); got != want {
			t.Fatalf("response %d = %v; want %v", resp, got, want)
		}
	}
}

func TestClipboardCallbackReusesSlotAndRejectsStaleTokens(t *testing.T) {
	s := New().(*linuxShell)
	buffer := capsCString("clipboard π\ntext")
	for range 256 {
		op := newCapsOperation(s, false, false)
		capsCall(capsClipboardCallback, 0, uintptr(unsafe.Pointer(&buffer[0])), op.id)
		<-op.done
		if op.result.err != nil || op.result.text != "clipboard π\ntext" {
			t.Fatalf("result = %#v", op.result)
		}
		if _, found := capsOperations.Load(op.id); found {
			t.Fatal("completed clipboard token retained")
		}
		capsCall(capsClipboardCallback, 0, 1, op.id)
	}
	runtime.KeepAlive(buffer)
	op := newCapsOperation(s, false, false)
	op.cancelled.Store(true)
	capsCall(capsClipboardCallback, 0, 0, op.id)
	<-op.done
	if !errors.Is(op.result.err, desktop.ErrCancelled) {
		t.Fatalf("cancelled result: %#v", op.result)
	}
}

func TestCapabilitiesShutdownCancelsOnlyOwningShell(t *testing.T) {
	s, other := New().(*linuxShell), New().(*linuxShell)
	first := newCapsOperation(s, false, false)
	second := newCapsOperation(other, false, false)
	defer other.closeCapabilities()
	s.closeCapabilities()
	select {
	case <-first.done:
	default:
		t.Fatal("pending operation did not finish")
	}
	if !errors.Is(first.result.err, desktop.ErrCancelled) {
		t.Fatalf("shutdown result: %v", first.result.err)
	}
	if _, found := capsOperations.Load(first.id); found {
		t.Fatal("shutdown retained token")
	}
	select {
	case <-second.done:
		t.Fatal("shutdown cancelled another shell")
	default:
	}
	capsCall(capsClipboardCallback, 0, 1, first.id)
}

func TestCapabilitiesResultPublishedOnce(t *testing.T) {
	op := newCapsOperation(New().(*linuxShell), false, false)
	defer capsOperations.Delete(op.id)
	var wg sync.WaitGroup
	for range 32 {
		wg.Add(1)
		go func() { defer wg.Done(); op.publish(capsResult{text: "done"}) }()
	}
	<-op.done
	if op.result.text != "done" {
		t.Fatalf("result = %#v", op.result)
	}
	wg.Wait()
}

func TestCapabilityDialogGateCancellation(t *testing.T) {
	s := New().(*linuxShell)
	release, err := s.acquireCaps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if _, err := s.acquireCaps(ctx); !errors.Is(err, desktop.ErrCancelled) {
		t.Fatalf("queued cancellation = %v", err)
	}
	release()
	if release, err = s.acquireCaps(context.Background()); err != nil {
		t.Fatal(err)
	}
	release()
}

func TestCapabilitiesStoppedShellDoesNotRetainOperations(t *testing.T) {
	s := New().(*linuxShell)
	if _, err := s.ReadText(nil); err == nil {
		t.Fatal("ReadText succeeded before Run")
	}
	if err := s.WriteText(nil, "text"); err == nil {
		t.Fatal("WriteText succeeded before Run")
	}
	capsOperations.Range(func(_, value any) bool {
		if value.(*capsOperation).shell == s {
			t.Error("failed dispatch retained operation")
		}
		return true
	})
}

var capsTestIdleQueue = make(chan [2]uintptr, 4)
var capsTestIdleCallback = ffi.NewCallback(func(a *ffi.Args) uintptr {
	capsTestIdleQueue <- [2]uintptr{a.Int[0], a.Int[1]}
	return 1
})

func TestCancellationCleanupSurvivesAbandonedMainDispatch(t *testing.T) {
	previous := gtk.Sym.GIdleAdd
	gtk.Sym.GIdleAdd = capsTestIdleCallback
	defer func() { gtk.Sym.GIdleAdd = previous }()
	s := New().(*linuxShell)
	s.running.Store(true)
	op := newCapsOperation(s, false, true)
	defer capsOperations.Delete(op.id)
	op.started.Store(true)
	op.queueCleanup()
	op.queueCleanup()
	var queued [2]uintptr
	select {
	case queued = <-capsTestIdleQueue:
	default:
		t.Fatal("cleanup not queued")
	}
	if queued != [2]uintptr{capsCleanupCallback, op.id} {
		t.Fatalf("unexpected idle callback: %v", queued)
	}
	select {
	case <-capsTestIdleQueue:
		t.Fatal("cleanup queued twice")
	default:
	}
	cancelShellJobs(s)
	capsCall(queued[0], queued[1])
	select {
	case <-op.done:
	default:
		t.Fatal("delayed cleanup did not complete")
	}
	if !errors.Is(op.result.err, desktop.ErrCancelled) {
		t.Fatalf("result: %v", op.result.err)
	}
	if _, found := capsOperations.Load(op.id); found {
		t.Fatal("cleanup retained token")
	}
	capsCall(queued[0], queued[1])
}

// --- Activation unit tests ---

func TestActivationURLBoundary(t *testing.T) {
	for _, raw := range []string{"notes://a/x?x=%2f#frag", "NOTES://a/x", "notes://"} {
		if !validActivationURL(raw, "notes") {
			t.Errorf("refused %q", raw)
		}
	}
	for _, raw := range []string{"https://a/x", "", "notes://a/\x00x", "notes://a/\xff", "notes://a/\n", "notes://a/" + strings.Repeat("x", 2048)} {
		if validActivationURL(raw, "notes") {
			t.Errorf("accepted unsafe %q", raw)
		}
	}
	exact := "notes://" + strings.Repeat("a", activationURLLimit-len("notes://"))
	if !validActivationURL(exact, "notes") || validActivationURL(exact+"a", "notes") {
		t.Fatal("exact byte limit mismatch")
	}
	for _, s := range []string{"", "Notes", "1notes", "note_s", strings.Repeat("a", 33)} {
		if validActivationScheme(s) {
			t.Errorf("accepted scheme %q", s)
		}
	}
	for _, s := range []string{"n", "notes", "notes+test-v1.x"} {
		if !validActivationScheme(s) {
			t.Errorf("refused scheme %q", s)
		}
	}
}

func TestActivationIdentityAndArgBound(t *testing.T) {
	if activationIdentity("1.example") != activationIdentity("1.example") || activationIdentity("1.example") == activationIdentity("2.example") {
		t.Fatal("identity stability/uniqueness failed")
	}
	if !strings.HasPrefix(activationIdentity(".app"), "dev.gofastr.Desktop.i") {
		t.Fatal("identity is not a valid bus name")
	}
	args := []string{"--serve", "https://wrong"}
	for i := range 20 {
		args = append(args, fmt.Sprintf("notes://q/%d", i))
	}
	if got := activationURLs(args, "notes"); len(got) != 16 || got[0] != "notes://q/4" || got[15] != "notes://q/19" {
		t.Fatalf("bounded argv=%q", got)
	}
}

func TestActivationDeliveryBeforeAttachAndBlockedCallback(t *testing.T) {
	var d activationDelivery
	for i := range 20 {
		d.enqueue(fmt.Sprint(i))
	}
	entered, unblock, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var mu sync.Mutex
	var got []string
	d.attach(func(raw string) {
		mu.Lock()
		got = append(got, raw)
		n := len(got)
		mu.Unlock()
		if n == 1 {
			close(entered)
			<-unblock
		}
		if raw == "last" {
			close(finished)
		}
	}, nil)
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("delivery never started")
	}
	for i := range 20 {
		d.enqueue(fmt.Sprintf("later-%d", i))
	}
	d.enqueue("last")
	d.mu.Lock()
	n := len(d.pending)
	d.mu.Unlock()
	if n != 16 {
		t.Fatalf("pending=%d", n)
	}
	close(unblock)
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("delivery stalled")
	}
	d.close()
	d.enqueue("after-close")
	mu.Lock()
	defer mu.Unlock()
	want := []string{"4"}
	for i := 5; i < 20; i++ {
		want = append(want, fmt.Sprintf("later-%d", i))
	}
	want = append(want, "last")
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("delivery=%q want=%q", got, want)
	}
}

func TestActivationDisabledIsLazy(t *testing.T) {
	shell := New().(*linuxShell)
	if handled, urls, err := shell.PrepareLaunch("", "ignored title", ""); handled || urls != nil || err != nil || shell.activation != nil {
		t.Fatalf("disabled launch=%v %v %v", handled, urls, err)
	}
	shell.ReleaseLaunch()
	shell.ReleaseLaunch()
}

func TestActivationCallbackPanicDoesNotStopDelivery(t *testing.T) {
	var d activationDelivery
	focused := make(chan struct{})
	d.attach(func(string) { panic("fixture") }, func() { close(focused) })
	d.enqueue("notes://panic")
	d.enqueue("")
	select {
	case <-focused:
	case <-time.After(time.Second):
		t.Fatal("panic stopped delivery")
	}
	d.close()
}

func TestActivationSessionAddressBoundary(t *testing.T) {
	for _, address := range []string{
		"unix:path=/run/user/1000/bus", "unix:abstract=/tmp/dbus-AbC+09",
		"unix:path=/tmp/a%20b%3b%2c%25+socket,guid=0123456789abcdef0123456789abcdef",
		"unix:%70ath=/tmp/socket;unix:abstract=other%3baddress",
	} {
		if !validActivationAddress(address) {
			t.Errorf("refused valid address %q", address)
		}
	}
	for _, address := range []string{
		"", "autolaunch:", "tcp:host=localhost,port=1", "unix:path=/tmp/a;autolaunch:",
		"unix:path=/tmp/a;tcp:host=localhost,port=1", "unix:path=/tmp/a;", ";unix:path=/tmp/a",
		"UNIX:path=/tmp/a", "unix:", "unix:path", "unix:path=", "unix:abstract=",
		"unix:path=relative", "unix:path=/tmp/%zz", "unix:path=/tmp/%00hidden", "unix:path=/tmp/\x00hidden",
		"unix:path=/tmp/a,abstract=a", "unix:path=/tmp/a,path=/tmp/b", "unix:path=/tmp/a,%70ath=/tmp/b",
		"unix:dir=/tmp", "unix:tmpdir=/tmp", "unix:path=/tmp/a,unknown=x", "unix:path=/tmp/a,guid=invalid",
		"unix:path=/tmp/\xff", "unix:abstract=" + strings.Repeat("a", 4096),
	} {
		if validActivationAddress(address) {
			t.Errorf("accepted invalid address %q", address)
		}
	}
}

// --- Tray model unit tests ---

func TestTrayModelRecoveryAndBounds(t *testing.T) {
	model, err := newTrayModel(context.Background(), desktop.WindowConfig{AppID: "dev.gofastr.tray", Title: "App", Tray: &desktop.Tray{Title: "App"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(model.root.children) != 2 || model.root.children[0].plan.Role != desktop.RoleShow || model.root.children[1].plan.Role != desktop.RoleQuit {
		t.Fatal("missing top-level recovery actions")
	}
	if len(model.argb) == 0 || model.width != 24 || model.height != 24 {
		t.Fatal("title-only tray has no fallback icon")
	}
	deep := desktop.MenuItem{}
	for range 12 {
		deep = desktop.MenuItem{Children: []desktop.MenuItem{deep}}
	}
	for _, tray := range []*desktop.Tray{
		{Title: strings.Repeat("x", trayTextLimit+1)}, {Title: "nul\x00"},
		{Menu: &desktop.Menu{Items: make([]desktop.MenuItem, trayNodeLimit)}},
		{Menu: &desktop.Menu{Items: []desktop.MenuItem{deep}}},
	} {
		if _, err := newTrayModel(context.Background(), desktop.WindowConfig{Tray: tray}); err == nil {
			t.Fatal("unbounded or malformed tray accepted")
		}
	}
}

func TestTrayIconARGB(t *testing.T) {
	img := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	img.SetNRGBA(0, 0, color.NRGBA{R: 200, G: 100, B: 50, A: 128})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	w, h, argb, err := trayIcon(buf.Bytes())
	if err != nil || w != 1 || h != 1 || !bytes.Equal(argb, []byte{128, 200, 100, 50}) {
		t.Fatalf("ARGB=%v size=%dx%d err=%v", argb, w, h, err)
	}
	for _, data := range [][]byte{[]byte("not png"), make([]byte, trayIconLimit+1), buf.Bytes()[:12]} {
		if _, _, _, err := trayIcon(data); err == nil {
			t.Fatal("invalid icon accepted")
		}
	}
}

func TestTrayRecoveryState(t *testing.T) {
	b := newTrayBroker(&trayModel{}, nil, nil)
	b.setAvailable(false)
	if len(b.recovery) != 0 {
		t.Fatal("initial no-host was a loss")
	}
	b.setAvailable(true)
	if !b.available.Load() {
		t.Fatal("host not available")
	}
	b.setAvailable(false)
	if b.available.Load() || len(b.recovery) != 1 {
		t.Fatal("host loss did not queue recovery")
	}
	b.setAvailable(false)
	if len(b.recovery) != 1 {
		t.Fatal("recovery queue unbounded")
	}
	b.stopping.Store(true)
	b.setAvailable(true)
	if b.available.Load() {
		t.Fatal("stale proof resurrected stopped tray")
	}
	for range 16 {
		if b.enqueue(trayAction{}) {
			t.Fatal("stopped broker accepted action")
		}
	}
	b.stopping.Store(false)
	for range 16 {
		if !b.enqueue(trayAction{}) {
			t.Fatal("bounded queue rejected capacity")
		}
	}
	if b.enqueue(trayAction{}) {
		t.Fatal("unbounded action queue")
	}
}

func TestTrayRecoveryRetries(t *testing.T) {
	var tries atomic.Int32
	revealed := make(chan struct{}, 1)
	b := newTrayBroker(&trayModel{}, nil, func() bool {
		if tries.Add(1) == 1 {
			return false
		}
		revealed <- struct{}{}
		return true
	})
	go b.deliver()
	defer close(b.stop)
	b.setAvailable(true)
	b.setAvailable(false)
	select {
	case <-revealed:
	case <-time.After(time.Second):
		t.Fatal("recovery lost")
	}
	if tries.Load() != 2 {
		t.Fatalf("recovery tries=%d", tries.Load())
	}
}

func TestTrayCallbackPanicContained(t *testing.T) {
	var actions, recoveries atomic.Int32
	completed := make(chan struct{}, 1)
	b := newTrayBroker(&trayModel{}, func(trayAction) {
		if actions.Add(1) == 1 {
			panic("fixture action")
		}
		completed <- struct{}{}
	}, func() bool {
		if recoveries.Add(1) == 1 {
			panic("fixture recovery")
		}
		return true
	})
	go b.deliver()
	defer close(b.stop)
	b.setAvailable(true)
	b.setAvailable(false)
	b.enqueue(trayAction{})
	b.enqueue(trayAction{})
	select {
	case <-completed:
	case <-time.After(2 * time.Second):
		t.Fatal("callback panic stopped delivery")
	}
	for deadline := time.Now().Add(time.Second); recoveries.Load() < 2; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("panic stopped recovery retry")
		}
	}
}

func TestTrayBlockedCallbackBoundAndRecovery(t *testing.T) {
	entered, release := make(chan struct{}, 1), make(chan struct{})
	revealed, shown, quit := make(chan struct{}, 1), make(chan struct{}, 1), make(chan struct{}, 1)
	var calls atomic.Int32
	s := New().(*linuxShell)
	s.cfg.OnMenu = func(string) {
		if calls.Add(1) == 1 {
			entered <- struct{}{}
		}
		<-release
	}
	state := &trayWindowState{window: &linuxWindow{shell: s}}
	b := newTrayBroker(&trayModel{}, func(action trayAction) {
		switch action.plan.Role {
		case desktop.RoleShow:
			shown <- struct{}{}
		case desktop.RoleQuit:
			state.action(action)
			quit <- struct{}{}
		default:
			state.action(action)
		}
	}, func() bool { revealed <- struct{}{}; return true })
	go b.deliver()
	defer close(b.stop)
	defer close(release)
	b.enqueue(trayAction{id: "blocked"})
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("callback did not start")
	}
	for range 16 {
		if !b.enqueue(trayAction{id: "blocked"}) {
			t.Fatal("queue rejected capacity")
		}
	}
	if b.enqueue(trayAction{id: "blocked"}) {
		t.Fatal("blocked callback did not bound pending actions")
	}
	b.setAvailable(true)
	b.setAvailable(false)
	b.enqueue(trayAction{plan: desktop.MenuItemPlan{Role: desktop.RoleShow}})
	b.enqueue(trayAction{plan: desktop.MenuItemPlan{Role: desktop.RoleQuit}})
	for _, completed := range []<-chan struct{}{revealed, shown, quit} {
		select {
		case <-completed:
		case <-time.After(time.Second):
			t.Fatal("blocked callback suppressed recovery, Show or Quit")
		}
	}
	if calls.Load() != 1 || !s.quitting.Load() || len(b.actions) != 16 {
		t.Fatal("delivery bound mismatch")
	}
}

func TestTrayPrefersDedicatedCallback(t *testing.T) {
	s := New().(*linuxShell)
	var ordinary, tray int
	s.cfg.OnMenu = func(string) { ordinary++ }
	s.cfg.OnTrayMenu = func(string) { tray++ }
	(&trayWindowState{window: &linuxWindow{shell: s}}).action(trayAction{id: "configured"})
	if tray != 1 || ordinary != 0 {
		t.Fatal("tray did not use dedicated callback")
	}
}

func TestTrayStoppedDeliveryDiscardsPending(t *testing.T) {
	var calls atomic.Int32
	for range 64 {
		b := newTrayBroker(&trayModel{}, func(trayAction) { calls.Add(1) }, nil)
		b.enqueue(trayAction{id: "pending"})
		close(b.stop)
		b.deliver()
	}
	if calls.Load() != 0 {
		t.Fatal("stopped tray delivered pending callback")
	}
}
