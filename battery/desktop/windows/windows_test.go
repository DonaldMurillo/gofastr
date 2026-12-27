package windows

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

func playBalloons(sent int, events []uint32) (clicked []string) {
	var line balloonLine
	for i := range sent {
		line.send(desktop.Notification{Title: fmt.Sprintf("n%d", i)}, time.Now())
	}
	for _, event := range events {
		n, click := line.handle(event)
		switch {
		case click && n != nil:
			clicked = append(clicked, n.Title)
		case click:
			clicked = append(clicked, "?")
		}
	}
	return clicked
}

func TestBalloonClickBelongsToTheOneOnScreen(t *testing.T) {
	const show, hide, timeout, click = ninBalloonShow, ninBalloonHide, ninBalloonTimeout, ninBalloonUserClick
	for _, c := range []struct {
		name   string
		sent   int
		events []uint32
		want   []string
	}{
		{"one", 1, []uint32{show, click}, []string{"n0"}},
		{"the second waits behind the first", 2, []uint32{show, click, show, click}, []string{"n0", "n1"}},
		{"the first timed out", 2, []uint32{show, timeout, show, click}, []string{"n1"}},
		{"the first was replaced", 2, []uint32{show, hide, show, click}, []string{"n1"}},
		{"the first was replaced without a hide", 2, []uint32{show, show, click}, []string{"n1"}},
		{"quiet time kept the first off the screen", 2, []uint32{hide, show, click}, []string{"n1"}},
		{"a second click", 1, []uint32{show, click, click}, []string{"n0", "?"}},
		{"a click after the timeout", 1, []uint32{show, timeout, click}, []string{"?"}},
		{"no show message, one candidate", 1, []uint32{click}, []string{"n0"}},
		{"no show message, two candidates", 2, []uint32{click}, []string{"?"}},
		{"nothing was sent", 0, []uint32{show, hide, timeout, click}, []string{"?"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := playBalloons(c.sent, c.events); fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("clicked %v, want %v", got, c.want)
			}
		})
	}
}

func TestBalloonLineForgetsWhatWindowsDropped(t *testing.T) {
	var line balloonLine
	start := time.Now()
	line.send(desktop.Notification{Title: "dropped"}, start)
	line.send(desktop.Notification{Title: "refused"}, start)
	line.refused()
	line.send(desktop.Notification{Title: "later"}, start.Add(balloonShowWait+time.Second))
	line.handle(ninBalloonShow)
	if n, _ := line.handle(ninBalloonUserClick); n == nil || n.Title != "later" {
		t.Fatalf("clicked %+v, want later", n)
	}
	line.send(desktop.Notification{Title: "a"}, start)
	line.handle(ninBalloonShow)
	line.send(desktop.Notification{Title: "b"}, start)
	line.send(desktop.Notification{Title: "c"}, start.Add(time.Minute))
	line.handle(ninBalloonTimeout)
	line.handle(ninBalloonShow)
	if n, _ := line.handle(ninBalloonUserClick); n == nil || n.Title != "b" {
		t.Fatalf("clicked %+v, want b", n)
	}
}

func TestBalloonLineIsBounded(t *testing.T) {
	var line balloonLine
	for i := range maxWaitingBalloons * 3 {
		line.send(desktop.Notification{Title: fmt.Sprint(i)}, time.Now())
	}
	if len(line.waiting) != maxWaitingBalloons {
		t.Fatalf("%d balloons wait, want %d", len(line.waiting), maxWaitingBalloons)
	}
}

func TestTrayMenuNeedsRecovery(t *testing.T) {
	for _, test := range []struct {
		name string
		tray *desktop.Tray
		want bool
	}{
		{"no tray", nil, false},
		{"no menu", &desktop.Tray{}, false},
		{"close hides", &desktop.Tray{CloseHidesWindow: true}, true},
		{"explicit menu", &desktop.Tray{Menu: &desktop.Menu{}}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldPlanTrayMenu(test.tray); got != test.want {
				t.Fatalf("plan tray menu = %v, want %v", got, test.want)
			}
			if !test.want {
				return
			}
			var actions []string
			rows := desktop.PlanTrayMenu(t.Context(), test.tray, "Notes", &actions)
			if test.tray.CloseHidesWindow && (len(rows) == 0 || rows[0].Role != desktop.RoleShow) {
				t.Fatalf("close-hiding tray has no Show action: %+v", rows)
			}
		})
	}
}

func TestTrayRegistrationTracksAdd(t *testing.T) {
	var state trayRegistration
	for _, result := range []bool{false, true, false, true} {
		calls := 0
		state.add = func() bool { calls++; return result }
		state.register()
		if calls != 1 || state.live != result {
			t.Fatalf("add result %v: live=%v calls=%d", result, state.live, calls)
		}
	}
}

func TestTrayLifecycleDecisions(t *testing.T) {
	for _, test := range []struct {
		name       string
		results    []bool
		hidden     bool
		closeHides bool
		wantHide   bool
		wantShow   int
	}{
		{"initial failure", []bool{false}, false, true, false, 0},
		{"initial success", []bool{true}, false, true, true, 0},
		{"recover initial failure", []bool{false, true}, false, true, true, 0},
		{"recover hidden icon", []bool{true, true}, true, true, true, 0},
		{"failed hidden recovery", []bool{true, false}, true, true, false, 1},
		{"failed visible recovery", []bool{true, false}, false, true, false, 0},
		{"nonhiding tray", []bool{true, false}, true, false, false, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			adds, shows := 0, 0
			state := trayRegistration{
				closeHides: test.closeHides, taskbarCreated: 0x9000,
				add:     func() bool { result := test.results[adds]; adds++; return result },
				visible: func() bool { return !test.hidden },
				show:    func() { shows++ },
			}
			state.register()
			if len(test.results) > 1 && !state.handleMessage(0x9000, true) {
				t.Fatal("TaskbarCreated was not handled")
			}
			if adds != len(test.results) || shows != test.wantShow || state.hideOnClose(true, nil) != test.wantHide {
				t.Fatalf("add=%d show=%d hide=%v", adds, shows, state.hideOnClose(true, nil))
			}
			if state.hideOnClose(false, nil) || state.hideOnClose(true, errors.New("shutdown")) {
				t.Fatal("secondary window or failed run may not hide on close")
			}
		})
	}
}

func TestTrayIgnoresOtherMessages(t *testing.T) {
	for _, test := range []struct {
		name                string
		registered, message uint32
		mainWindow          bool
	}{
		{"another message", 0x9000, 0x9001, true},
		{"secondary window", 0x9000, 0x9000, false},
		{"zero message", 0, 0, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if (&trayRegistration{taskbarCreated: test.registered}).handleMessage(test.message, test.mainWindow) {
				t.Fatal("unrelated message triggered tray recovery")
			}
		})
	}
}

func TestClosedHandlesRefuseNativeCalls(t *testing.T) {
	for _, test := range []struct {
		name         string
		handle       uintptr
		closed, open bool
	}{
		{name: "uninitialized"},
		{name: "destroyed", handle: 42, closed: true},
		{name: "recycled", handle: 901, closed: true},
		{name: "open", handle: 77, open: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			calls, nativeErr := 0, errors.New("native failure")
			err := withWindowHandle(test.handle, test.closed, func(handle uintptr) error {
				calls++
				if handle != test.handle {
					t.Errorf("native handle = %d, want %d", handle, test.handle)
				}
				return nativeErr
			})
			if test.open {
				if calls != 1 || err != nativeErr {
					t.Fatalf("live handle: calls=%d error=%v", calls, err)
				}
			} else if calls != 0 || err == nil {
				t.Fatalf("closed handle reached native API: calls=%d error=%v", calls, err)
			}
		})
	}
}

func TestClosedRefusalIsShared(t *testing.T) {
	if err := withWindowHandle(901, true, func(uintptr) error {
		t.Fatal("closed window reached native call")
		return nil
	}); err != desktop.ErrWindowClosed {
		t.Fatalf("error = %#v, want ErrWindowClosed", err)
	}
}
