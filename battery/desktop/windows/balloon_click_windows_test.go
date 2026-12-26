//go:build windows && amd64

package windows

import (
	"testing"

	"github.com/DonaldMurillo/gofastr/battery/desktop"
)

// The tray icon's callback message, as wndProc hands it over.
func TestTrayMessageReportsABalloonClick(t *testing.T) {
	var clicks []desktop.Notification
	s := &winShell{tray: &trayState{}, onNotificationClick: func(n desktop.Notification) { clicks = append(clicks, n) }}
	want := desktop.Notification{Title: "Report ready", Path: "/report"}
	s.tray.balloons.waiting = []waitingBalloon{{n: want}}
	for _, event := range []uintptr{ninBalloonShow, ninBalloonUserClick, ninBalloonUserClick} {
		s.onTrayMessage(event)
	}
	if len(clicks) != 1 || clicks[0] != want {
		t.Fatalf("clicks = %+v, want %+v once", clicks, want)
	}
}
