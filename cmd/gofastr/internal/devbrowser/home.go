package devbrowser

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

// stayHome stops the tab itself from going to any address but the app's. A frame within a page may still show another
// site, as it does for a visitor.
func (l *pageLog) stayHome(tab context.Context) error {
	return chromedp.Do(tab, chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		err := chromedp.Listen(tab, func(ev any) {
			if paused, ok := ev.(*fetch.EventRequestPaused); ok {
				// The answer cannot be sent from the listener itself.
				go l.answer(tab, paused, string(paused.FrameID) == string(t.TargetID))
			}
		})
		if err != nil {
			return err
		}
		_, err = chromedp.Call(ctx, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*", ResourceType: network.ResourceTypeDocument}}})
		return err
	}))
}

func (l *pageLog) answer(tab context.Context, ev *fetch.EventRequestPaused, top bool) {
	if top && !l.isHome(ev.Request.URL) {
		// Aborted leaves the page it came from in place.
		_, _ = chromedp.Call(tab, fetch.FailRequest, fetch.FailRequestParams{RequestID: ev.RequestID, ErrorReason: network.ErrorReasonAborted})
		return
	}
	_, _ = chromedp.Call(tab, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
}

func (l *pageLog) setHome(app string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.home, l.away = app, ""
}

func (l *pageLog) isHome(raw string) bool {
	l.mu.Lock()
	home := l.home
	l.mu.Unlock()
	if sameApp(home, raw) {
		return true
	}
	l.print(fmt.Sprintf("the page tried to open %s, which is not this app; the browser stayed here", origin(raw)))
	l.mu.Lock()
	defer l.mu.Unlock()
	l.away = origin(raw)
	return false
}

// leftFor is the site the last opened page tried to go to, or "".
func (l *pageLog) leftFor() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.away
}

// sameApp takes every loopback name of the app's port for the app: a page may link to localhost and be open at 127.0.0.1.
func sameApp(home, raw string) bool {
	a, errA := url.Parse(home)
	b, errB := url.Parse(raw)
	if errA != nil || errB != nil {
		return false
	}
	return a.Scheme == b.Scheme && a.Port() == b.Port() && (a.Host == b.Host || loopback(a) && loopback(b))
}

func loopback(u *url.URL) bool {
	return netguard.IsLoopbackAuthority(u.Host) || strings.HasSuffix(u.Hostname(), ".localhost")
}
