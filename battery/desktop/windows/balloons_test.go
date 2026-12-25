package windows

import (
	"fmt"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

func TestBalloonClickBelongsToTheOneOnScreen(t *testing.T) {
	const show, hide, timeout, click = ninBalloonShow, ninBalloonHide, ninBalloonTimeout, ninBalloonUserClick
	for _, c := range []struct {
		name   string
		sent   int
		events []uint32
		want   []string // "?" is a click on no known notification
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
			got := playBalloons(c.sent, c.events)
			if fmt.Sprint(got) != fmt.Sprint(c.want) {
				t.Fatalf("clicked %v, want %v", got, c.want)
			}
		})
	}
}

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

func TestBalloonLineForgetsWhatWindowsDropped(t *testing.T) {
	var line balloonLine
	start := time.Now()
	line.send(desktop.Notification{Title: "dropped"}, start)
	line.send(desktop.Notification{Title: "refused"}, start)
	line.refused()
	line.send(desktop.Notification{Title: "later"}, start.Add(balloonShowWait+time.Second))
	line.handle(ninBalloonShow)
	if n, _ := line.handle(ninBalloonUserClick); n == nil || n.Title != "later" {
		t.Fatalf("clicked %+v, want the balloon on screen", n)
	}

	// One waiting behind a balloon on screen is late, not dropped.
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
