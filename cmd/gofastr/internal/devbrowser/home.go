package devbrowser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/netguard"
)

// stayHome keeps the browser on the app and in one tab. A frame within a page may still show another site.
func (l *pageLog) stayHome(tab context.Context) error {
	own := chromedp.FromContext(tab).Target.TargetID
	return errors.Join(
		chromedp.ListenBrowser(tab, func(ev any) {
			switch ev := ev.(type) {
			case *fetch.EventRequestPaused:
				go l.answer(tab, own, ev)
			case *target.EventTargetCreated:
				if ev.TargetInfo.Type == "page" && ev.TargetInfo.TargetID != own {
					l.windowOpened(ev.TargetInfo)
					go func() {
						_ = callBrowser(tab, target.CloseTarget, target.CloseTargetParams{TargetID: ev.TargetInfo.TargetID})
					}()
				}
			}
		}),
		chromedp.Listen(tab, func(ev any) {
			if opened, ok := ev.(*page.EventWindowOpen); ok {
				l.windowClosed(cmp.Or(opened.URL, "about:blank"))
			}
		}),
		callBrowser(tab, target.SetDiscoverTargets, target.SetDiscoverTargetsParams{Discover: true}),
		callBrowser(tab, fetch.Enable, fetch.EnableParams{Patterns: []*fetch.RequestPattern{{URLPattern: "*", ResourceType: network.ResourceTypeDocument}}}),
	)
}

func callBrowser[P, R any](ctx context.Context, cmd cdp.Command[P, R], params P) error {
	_, err := chromedp.CallBrowser(ctx, cmd, params)
	return err
}

func (l *pageLog) answer(tab context.Context, own target.ID, ev *fetch.EventRequestPaused) {
	if l.refuses(own, target.ID(ev.FrameID), ev.Request.URL) {
		_ = callBrowser(tab, fetch.FailRequest, fetch.FailRequestParams{RequestID: ev.RequestID, ErrorReason: network.ErrorReasonAborted})
		return
	}
	_ = callBrowser(tab, fetch.ContinueRequest, fetch.ContinueRequestParams{RequestID: ev.RequestID})
}

// The top frame of a tab or window has its target's ID.
func (l *pageLog) refuses(own, frame target.ID, url string) bool {
	if l.isWindow(frame) {
		l.windowClosed(url)
		return true
	}
	return frame == own && !l.isHome(url)
}

func (l *pageLog) windowOpened(on *target.Info) {
	l.mu.Lock()
	if l.windows == nil {
		l.windows = map[target.ID]bool{}
	}
	l.windows[on.TargetID] = true
	l.mu.Unlock()
	// Chrome announces every window that has an opener with an EventWindowOpen too.
	if on.URL != "" || on.OpenerID == "" {
		l.windowClosed(cmp.Or(on.URL, "an address it did not give"))
	}
}

func (l *pageLog) isWindow(frame target.ID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.windows[frame]
}

// windowClosed is called for each sign of a window: Chrome's versions differ in which of them a ctrl+click gives.
func (l *pageLog) windowClosed(url string) {
	l.printOnce(fmt.Sprintf("the page tried to open %s in a new window, which was closed; to see a page of the app, open its path", url))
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
