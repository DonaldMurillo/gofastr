// Package devbrowser drives one headless browser tab over the app that gofastr dev runs, for the tools of gofastr dev mcp.
package devbrowser

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/browserpath"
)

const (
	navigateBudget = 30 * time.Second
	callBudget     = 60 * time.Second

	defaultWidth  = 1280
	defaultHeight = 800
	phoneWidth    = 390
	phoneHeight   = 844
)

// ErrNoPage is returned by every call that needs an open page before there is one.
var ErrNoPage = errors.New("no page is open: call browser_open first")

// Browser is one tab, started by the first Open. One call uses it at a time.
type Browser struct {
	turn  chan struct{}
	tab   context.Context
	close context.CancelFunc
	log   *pageLog
}

// New returns a Browser that has started nothing yet.
func New() *Browser { return &Browser{turn: make(chan struct{}, 1)} }

// Close ends the browser, if one runs.
func (b *Browser) Close() {
	b.turn <- struct{}{}
	defer func() { <-b.turn }()
	b.stop()
}

func (b *Browser) stop() {
	if b.close != nil {
		b.close()
	}
	b.tab, b.close = nil, nil
}

// use runs fn on the open tab under a deadline, and with the caller's cancellation.
func (b *Browser) use(ctx context.Context, budget time.Duration, fn func(tab context.Context) error) error {
	select {
	case b.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-b.turn }()
	if b.tab == nil {
		return ErrNoPage
	}
	tab, cancel := context.WithTimeout(b.tab, budget)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()
	return fn(tab)
}

// start opens the browser, or opens it again after it died. A caller that gives up ends a browser that is still starting,
// not one that has started.
func (b *Browser) start(ctx context.Context) error {
	select {
	case b.turn <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-b.turn }()
	if b.tab != nil && b.tab.Err() == nil {
		return nil
	}
	b.stop()
	if _, ok := browserpath.Find(); !ok {
		return errors.New("no Chrome, Chromium or Edge was found: install one, or set GOFASTR_BROWSER_PATH to its executable")
	}
	life, end := context.WithCancel(context.WithoutCancel(ctx))
	stillWanted := context.AfterFunc(ctx, end)
	browser, cancel, err := axetest.NewBrowserContext(life)
	if err != nil {
		end()
		return cmp.Or(ctx.Err(), err)
	}
	b.tab, b.close, b.log = browser, func() { cancel(); end() }, &pageLog{}
	err = errors.Join(b.log.follow(browser), b.log.stayHome(browser))
	if !stillWanted() {
		err = ctx.Err()
	}
	if err != nil {
		b.stop()
	}
	return err
}

// View is a page to open and how to look at it.
type View struct {
	URL           string
	Width, Height int
	Phone         bool
	Scheme        string // "light", "dark", or "" for the browser's own
	// Cookie signs the tab in; SignOut drops every cookie first.
	Cookie  *Cookie
	SignOut bool
}

// Cookie is a session cookie for the app.
type Cookie struct {
	Name, Value string
	Secure      bool
}

// Open shows v and reports the page.
func (b *Browser) Open(ctx context.Context, v View) (Report, error) {
	if err := b.start(ctx); err != nil {
		return Report{}, err
	}
	var out Report
	err := b.use(ctx, callBudget, func(tab context.Context) error {
		b.log.clear()
		b.log.setHome(v.URL)
		if err := chromedp.Do(tab, v.steps()...); err != nil {
			return err
		}
		status, err := b.visit(tab, v.URL)
		if err != nil {
			return err
		}
		if v.Scheme != "" {
			// A choice stored by an earlier visit would win over the scheme asked for.
			if err := chromedp.Do(tab, setScheme("auto")); err != nil {
				return err
			}
		}
		out, err = b.report(tab)
		out.Status = status
		return err
	})
	return out, err
}

func (b *Browser) visit(tab context.Context, url string) (status int64, err error) {
	nav, cancel := context.WithTimeout(tab, navigateBudget)
	defer cancel()
	resp, err := chromedp.RunResponse(nav, chromedp.Navigate(url))
	if err != nil {
		if site := b.log.leftFor(); site != "" {
			return 0, fmt.Errorf("%s sends the browser to %s, which is not this app: the browser opens only the app", url, site)
		}
		return 0, fmt.Errorf("open %s: %w", url, err)
	}
	if resp == nil {
		return 0, nil
	}
	return resp.Status, nil
}

func (v View) steps() []chromedp.Action[chromedp.Void] {
	width, height := int64(defaultWidth), int64(defaultHeight)
	var shape []chromedp.EmulateViewportOption
	if v.Phone {
		width, height = phoneWidth, phoneHeight
		shape = append(shape, chromedp.EmulateMobile, chromedp.EmulateTouch)
	}
	if v.Width > 0 {
		width = int64(v.Width)
	}
	if v.Height > 0 {
		height = int64(v.Height)
	}
	steps := []chromedp.Action[chromedp.Void]{
		chromedp.EmulateViewport(width, height, shape...),
		send(emulation.SetEmulatedMedia, emulation.SetEmulatedMediaParams{
			Features: []*emulation.MediaFeature{{Name: "prefers-color-scheme", Value: v.Scheme}},
		}),
	}
	if v.SignOut || v.Cookie != nil {
		steps = append(steps, send(network.ClearBrowserCookies, cdp.Empty{}))
	}
	if c := v.Cookie; c != nil {
		steps = append(steps, send(network.SetCookie, network.SetCookieParams{
			Name: c.Name, Value: c.Value, URL: v.URL, Path: "/", HTTPOnly: new(true), Secure: new(c.Secure), SameSite: network.CookieSameSiteStrict,
		}))
	}
	return steps
}

func send[P, R any](cmd cdp.Command[P, R], params P) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		_, err := cdp.Call(ctx, t, cmd, params)
		return err
	})
}
