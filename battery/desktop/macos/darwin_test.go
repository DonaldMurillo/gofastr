//go:build darwin && (arm64 || amd64)

package macos

import (
	"context"
	"errors"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/objc"
	"github.com/DonaldMurillo/gofastr/battery/desktop/internal/windowtest"
)

// fourCC packs a four-character Apple Event code the way AERegistry.h
// spells it ('GURL' is 0x4755524C), from the string, never a hex literal.
func fourCC(s string) uint32 {
	return uint32(s[0])<<24 | uint32(s[1])<<16 | uint32(s[2])<<8 | uint32(s[3])
}

func contextWithCancelAlreadyDone() (ctx context.Context) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

// twoScreens builds a primary screen 1440x900 at the origin (visible
// area losing a 25-point menu bar at the top) and a 1920x1080
// secondary to the right whose bottom sits at the same line.
func twoScreens() []screenInfo {
	return []screenInfo{
		{frame: objc.Rect{X: 0, Y: 0, W: 1440, H: 900}, visible: objc.Rect{X: 0, Y: 0, W: 1440, H: 875}},
		{frame: objc.Rect{X: 1440, Y: 0, W: 1920, H: 1000}, visible: objc.Rect{X: 1440, Y: 0, W: 1920, H: 975}},
	}
}

func TestGetURLCodesSpellGURL(t *testing.T) {
	for name, got := range map[string]uint32{"class": aeGetURLClass, "id": aeGetURLID} {
		if got != fourCC("GURL") {
			t.Errorf("GetURL event %s = %#x, want 'GURL' %#x", name, got, fourCC("GURL"))
		}
	}
	if aeKeyDirect != fourCC("----") {
		t.Errorf("direct-object keyword = %#x, want '----' %#x", aeKeyDirect, fourCC("----"))
	}
}

func TestDeepLinkLineKeepsArrivalOrder(t *testing.T) {
	prev := deepLinkOpen.Load()
	t.Cleanup(func() { deepLinkOpen.Store(prev) })
	var (
		mu      sync.Mutex
		order   []string
		once    sync.Once
		entered = make(chan struct{})
		release = make(chan struct{})
	)
	fn := func(raw string) {
		mu.Lock()
		order = append(order, raw)
		mu.Unlock()
		if raw == "notes://first" {
			once.Do(func() { close(entered) })
			<-release
		}
	}
	deepLinkOpen.Store(&fn)
	var l deepLinkLine
	l.push("notes://first")
	<-entered
	l.push("notes://second")
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	early := len(order)
	mu.Unlock()
	close(release)
	if early != 1 {
		t.Fatalf("OnDeepLink ran %d times while the first call was still running, want 1", early)
	}
	waitDeepLinkIdle(&l)
	mu.Lock()
	defer mu.Unlock()
	if len(order) != 2 || order[0] != "notes://first" || order[1] != "notes://second" {
		t.Fatalf("delivery order = %q, want [notes://first notes://second]", order)
	}
}

func waitDeepLinkIdle(l *deepLinkLine) {
	deadline := time.Now().Add(5 * time.Second)
	for {
		l.mu.Lock()
		idle := !l.draining
		l.mu.Unlock()
		if idle || time.Now().After(deadline) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestStyleMaskBits(t *testing.T) {
	fixed := false
	std := maskTitled | maskClosable | maskMiniaturizable | maskResizable
	cases := []struct {
		name  string
		style desktop.WindowStyle
		want  uintptr
	}{
		{"default", desktop.WindowStyle{}, std},
		{"hidden title", desktop.WindowStyle{Chrome: desktop.ChromeHiddenTitle}, std | maskFullSizeContentView},
		{"none", desktop.WindowStyle{Chrome: desktop.ChromeNone}, 0},
		{"panel default", desktop.WindowStyle{Panel: true}, std | maskNonactivatingPanel},
		{"panel none", desktop.WindowStyle{Chrome: desktop.ChromeNone, Panel: true}, maskNonactivatingPanel},
		{"fixed default", desktop.WindowStyle{Resizable: &fixed}, maskTitled | maskClosable | maskMiniaturizable},
		{"fixed none", desktop.WindowStyle{Chrome: desktop.ChromeNone, Resizable: &fixed}, 0},
	}
	for _, tc := range cases {
		if got := windowStyleMask(tc.style); got != tc.want {
			t.Errorf("%s: mask = %#x, want %#x", tc.name, got, tc.want)
		}
	}
	if got := windowStyleMask(desktop.WindowStyle{Resizable: &fixed}); got&maskResizable != 0 {
		t.Errorf("resizable=false kept the resizable bit: %#x", got)
	}
}

func TestStyleWindowLevel(t *testing.T) {
	for _, tc := range []struct {
		name  string
		style desktop.WindowStyle
		want  int
	}{
		{"default", desktop.WindowStyle{}, normalWindowLevel},
		{"float", desktop.WindowStyle{Float: true}, floatingWindowLevel},
		{"panel", desktop.WindowStyle{Panel: true}, floatingWindowLevel},
	} {
		if got := windowLevel(tc.style); got != tc.want {
			t.Errorf("%s level = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestWindowLaunchOrder(t *testing.T) {
	for _, tc := range []struct {
		panel    bool
		selector string
		activate bool
	}{
		{false, "makeKeyAndOrderFront:", true},
		{true, "orderFront:", false},
	} {
		order, activate := windowLaunchOrder(desktop.WindowStyle{Panel: tc.panel})
		if order != tc.selector || activate != tc.activate {
			t.Errorf("panel=%t: launch order = %q, activate = %t, want %q, %t",
				tc.panel, order, activate, tc.selector, tc.activate)
		}
	}
}

func TestStyleFrameOrigin(t *testing.T) {
	x, y := 40, 100
	for _, tc := range []struct {
		name         string
		style        desktop.WindowStyle
		wantX, wantY float64
		wantOK       bool
	}{
		{"top left corner", desktop.WindowStyle{X: &x, Y: &y}, 40, 500, true},
		{"flush top", desktop.WindowStyle{X: &x, Y: new(int)}, 40, 600, true},
		{"centered", desktop.WindowStyle{}, 0, 0, false},
		{"X without Y", desktop.WindowStyle{X: &x}, 0, 0, false},
		{"Y without X", desktop.WindowStyle{Y: &y}, 0, 0, false},
	} {
		gotX, gotY, ok := frameOrigin(tc.style, 200, 800)
		if ok != tc.wantOK || (tc.wantOK && (gotX != tc.wantX || gotY != tc.wantY)) {
			t.Errorf("%s: origin = (%v, %v, ok=%v), want (%v, %v, ok=%v)",
				tc.name, gotX, gotY, ok, tc.wantX, tc.wantY, tc.wantOK)
		}
	}
}

func TestStyleMaskUnified(t *testing.T) {
	want := maskTitled | maskClosable | maskMiniaturizable | maskResizable | maskFullSizeContentView
	if got := windowStyleMask(desktop.WindowStyle{Chrome: desktop.ChromeUnified}); got != want {
		t.Fatalf("unified mask = %#x, want %#x", got, want)
	}
	notResizable := false
	if got := windowStyleMask(desktop.WindowStyle{Chrome: desktop.ChromeUnified, Resizable: &notResizable}); got&maskResizable != 0 {
		t.Fatalf("unified fixed mask kept resizable: %#x", got)
	}
}

func TestResolveMaterial(t *testing.T) {
	for _, tc := range []struct {
		name  string
		style desktop.WindowMaterial
		glass bool
		want  desktop.WindowMaterial
	}{
		{"none on 26", desktop.MaterialNone, true, desktop.MaterialNone},
		{"none below 26", desktop.MaterialNone, false, desktop.MaterialNone},
		{"sidebar on 26", desktop.MaterialSidebar, true, desktop.MaterialSidebar},
		{"sidebar below 26", desktop.MaterialSidebar, false, desktop.MaterialSidebar},
		{"window on 26", desktop.MaterialWindow, true, desktop.MaterialGlass},
		{"window below 26", desktop.MaterialWindow, false, desktop.MaterialWindow},
		{"glass on 26", desktop.MaterialGlass, true, desktop.MaterialGlass},
		{"glass below 26", desktop.MaterialGlass, false, desktop.MaterialWindow},
		{"unknown", desktop.WindowMaterial("frosted"), true, desktop.MaterialNone},
	} {
		if got := resolveMaterial(tc.style, tc.glass); got != tc.want {
			t.Errorf("%s: resolveMaterial = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestToolbarStyleName(t *testing.T) {
	for v, want := range map[uintptr]string{
		0: "automatic", 1: "expanded", 2: "preference", 3: "unified", 4: "unifiedCompact", 9: "",
	} {
		if got := toolbarStyleName(v); got != want {
			t.Errorf("toolbarStyleName(%d) = %q, want %q", v, got, want)
		}
	}
}

func TestTitleVisibilityName(t *testing.T) {
	for v, want := range map[uintptr]string{0: "visible", 1: "hidden", 7: ""} {
		if got := titleVisibilityName(v); got != want {
			t.Errorf("titleVisibilityName(%d) = %q, want %q", v, got, want)
		}
	}
}

func TestShellConstructsLazy(t *testing.T) {
	if got := objc.DlopenCount(); got != 0 {
		t.Fatalf("objc.DlopenCount() = %d after package init, want 0", got)
	}
	s := New()
	if _, ok := s.(*darwinShell); !ok {
		t.Fatalf("New() = %T on macOS, want *darwinShell", s)
	}
	if got := objc.DlopenCount(); got != 0 {
		t.Fatalf("objc.DlopenCount() = %d after New(), want 0", got)
	}
	_ = s.Clipboard()
	_ = s.Dialogs()
	_ = s.Notifier()
	if got := objc.DlopenCount(); got != 0 {
		t.Fatalf("objc.DlopenCount() = %d after surface accessors, want 0", got)
	}
	s.Quit()
}

func TestShellPromptCancelledContext(t *testing.T) {
	s := New().(*darwinShell)
	d, err := s.Prompt(contextWithCancelAlreadyDone(), desktop.PermissionRequest{Capability: "c", Method: "m", Permission: "p"})
	if err == nil || err.Error() != desktop.ErrCancelled.Error() {
		t.Fatalf("Prompt with cancelled ctx: err = %v, want desktop.ErrCancelled", err)
	}
	if d != desktop.DecisionDeny {
		t.Fatalf("decision = %v, want desktop.DecisionDeny", d)
	}
	if objc.DlopenCount() != 0 {
		t.Fatalf("cancelled prompt loaded frameworks: %d", objc.DlopenCount())
	}
}

func TestShellPromptOverrideSeam(t *testing.T) {
	s := New().(*darwinShell)
	s.setPromptOverride(desktop.DecisionAllowOnce)
	if d, err := s.Prompt(context.Background(), desktop.PermissionRequest{}); err != nil || d != desktop.DecisionAllowOnce {
		t.Fatalf("override prompt: d=%v err=%v, want AllowOnce/nil", d, err)
	}
}

func TestDialogInputRefusedLikeOtherOS(t *testing.T) {
	s := New().(*darwinShell)
	calls := map[string]func() error{
		"open ext with ;": func() error {
			_, err := s.OpenFile(context.Background(), desktop.OpenOptions{Filters: []desktop.FileFilter{{Name: "Text", Extensions: []string{"txt;exe"}}}})
			return err
		},
		"open NUL name": func() error {
			_, err := s.OpenFile(context.Background(), desktop.OpenOptions{Filters: []desktop.FileFilter{{Name: "a\x00b", Extensions: []string{"txt"}}}})
			return err
		},
		"save name with /": func() error {
			_, err := s.SaveFile(context.Background(), desktop.SaveOptions{DefaultName: "../evil.txt"})
			return err
		},
	}
	for name, call := range calls {
		done := make(chan error, 1)
		go func() { done <- call() }()
		select {
		case err := <-done:
			var de *desktop.Error
			if !errors.As(err, &de) || de.Code != desktop.CodeInvalidInput {
				t.Errorf("%s: err = %v, want CodeInvalidInput", name, err)
			}
		case <-time.After(3 * time.Second):
			t.Errorf("%s: reached the panel instead of refusing", name)
		}
	}
	if objc.DlopenCount() != 0 {
		t.Fatalf("refused dialog loaded frameworks: %d", objc.DlopenCount())
	}
}

func TestClosedWindowRefusesMutations(t *testing.T) {
	windowtest.Closed(t, &darwinWindow{shell: New().(*darwinShell), id: "closed", title: "Original"})
}

func TestFrameFlipRoundTrips(t *testing.T) {
	screens := twoScreens()
	for _, f := range []desktop.Frame{
		{X: 0, Y: 0, Width: 800, Height: 600},
		{X: 100, Y: 850, Width: 200, Height: 40},
		{X: 1500, Y: 400, Width: 640, Height: 480},
		{X: 1400, Y: 890, Width: 100, Height: 100},
	} {
		rect := frameToRect(f, screens)
		if want := 900.0 - float64(f.Y) - float64(f.Height); rect.Y != want {
			t.Errorf("frame %+v: rect.Y = %v, want %v", f, rect.Y, want)
		}
		if got := rectToFrame(rect, screens); got != f {
			t.Errorf("round trip: %+v -> rect %+v -> %+v", f, rect, got)
		}
	}
}

func TestFrameFlipUsesPrimaryNotMainScreen(t *testing.T) {
	f := desktop.Frame{X: 1600, Y: 300, Width: 400, Height: 250}
	if rect := frameToRect(f, twoScreens()); rect.Y != 900-300-250 {
		t.Fatalf("secondary-screen frame flipped against the wrong base: rect.Y = %v, want %v", rect.Y, 900-300-250)
	}
	_ = frameToRect(f, nil)
}

func TestFrameVisibleOnScreens(t *testing.T) {
	screens := twoScreens()
	for _, f := range []desktop.Frame{
		{X: 10, Y: 30, Width: 800, Height: 600},
		{X: 1500, Y: 30, Width: 400, Height: 300},
		{X: 1400, Y: 400, Width: 260, Height: 100},
	} {
		if !frameVisibleOnScreens(f, screens) {
			t.Errorf("frame %+v should be visible", f)
		}
	}
	for _, f := range []desktop.Frame{
		{X: 4000, Y: 100, Width: 800, Height: 600},
		{X: -2000, Y: 100, Width: 800, Height: 600},
		{X: 1420, Y: 880, Width: 40, Height: 30},
		{X: 1430, Y: 100, Width: 45, Height: 300},
		{X: 10, Y: 0, Width: 0, Height: 600},
		{X: 100, Y: 0, Width: 400, Height: 60},
	} {
		if frameVisibleOnScreens(f, screens) {
			t.Errorf("frame %+v should be dropped", f)
		}
	}
	if frameVisibleOnScreens(desktop.Frame{X: 0, Y: 0, Width: 800, Height: 600}, nil) {
		t.Error("a frame with no screens to land on was kept")
	}
}

func TestScreenFlipBase(t *testing.T) {
	if got := screenFlipBase(twoScreens()); got != 900 {
		t.Fatalf("flip base = %v, want 900", got)
	}
	if got := screenFlipBase(nil); got != 0 {
		t.Fatalf("empty fallback = %v, want 0", got)
	}
}

func TestFrameFlipFloatsRound(t *testing.T) {
	screens := twoScreens()
	f := rectToFrame(objc.Rect{X: 10.4, Y: 100.6, W: 800.5, H: 600.49}, screens)
	if f.X != 10 || f.Y != 199 || f.Width != 801 || f.Height != 600 {
		t.Fatalf("rectToFrame rounded to %+v", f)
	}
	if math.Abs(frameToRect(f, screens).X-10.4) > 1 {
		t.Fatal("the rounded frame drifted from the original rect")
	}
}
