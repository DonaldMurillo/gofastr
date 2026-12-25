package windows

import (
	"time"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

// Events in the tray icon's callback message.
const (
	ninBalloonShow      = 0x0402
	ninBalloonHide      = 0x0403 // gone without a click or a timeout
	ninBalloonTimeout   = 0x0404
	ninBalloonUserClick = 0x0405
)

const (
	maxWaitingBalloons = 16
	balloonShowWait    = 10 * time.Second
)

type waitingBalloon struct {
	n    desktop.Notification
	sent time.Time
}

// balloonLine belongs to the UI thread.
type balloonLine struct {
	waiting []waitingBalloon
	shown   *desktop.Notification
}

// send comes before the native call, during which Windows may already answer.
func (l *balloonLine) send(n desktop.Notification, now time.Time) {
	for l.shown == nil && len(l.waiting) > 0 && now.Sub(l.waiting[0].sent) > balloonShowWait {
		l.waiting = l.waiting[1:]
	}
	l.waiting = append(l.waiting, waitingBalloon{n: n, sent: now})
	if len(l.waiting) > maxWaitingBalloons {
		l.waiting = l.waiting[1:]
	}
}

func (l *balloonLine) refused() {
	if n := len(l.waiting); n > 0 {
		l.waiting = l.waiting[:n-1]
	}
}

func (l *balloonLine) next() *desktop.Notification {
	if len(l.waiting) == 0 {
		return nil
	}
	n := l.waiting[0].n
	l.waiting = l.waiting[1:]
	return &n
}

// handle answers clicked for a click, with a nil n when it fits no single notification.
func (l *balloonLine) handle(event uint32) (n *desktop.Notification, clicked bool) {
	switch event {
	case ninBalloonShow:
		l.shown = l.next()
	case ninBalloonHide:
		if l.shown == nil {
			l.next() // suppressed before it appeared, as in quiet time
		}
		l.shown = nil
	case ninBalloonTimeout:
		l.shown = nil
	case ninBalloonUserClick:
		n = l.shown
		l.shown = nil
		if n == nil && len(l.waiting) == 1 {
			n = l.next()
		}
		return n, true
	}
	return nil, false
}
