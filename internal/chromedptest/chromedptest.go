// Package chromedptest boots the headless Chrome behind the repository's
// chromedp-driven tests: one shared Chrome per allocator option set, and
// an isolated BrowserContext and window per Context call.
package chromedptest

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

const (
	defaultWindowW      = 1024
	defaultWindowH      = 768
	defaultTimeout      = 60 * time.Second
	defaultStartTimeout = 90 * time.Second
	disposeTimeout      = 10 * time.Second
)

type config struct {
	windowW      int
	windowH      int
	timeout      time.Duration
	noDeadline   bool
	startTimeout time.Duration
	extra        []chromedp.ExecAllocatorOption
}

// Option customizes Context's browser allocation and deadline.
type Option func(*config)

// WindowSize overrides the default 1024x768 window and page viewport.
func WindowSize(w, h int) Option {
	return func(c *config) { c.windowW, c.windowH = w, h }
}

// Timeout overrides the default 60s deadline carried by the returned context.
func Timeout(d time.Duration) Option {
	return func(c *config) { c.timeout = d }
}

// WithoutDeadline leaves child tabs free to set independent deadlines.
// Startup watchdogs and test cleanup still apply.
func WithoutDeadline() Option {
	return func(c *config) { c.noDeadline = true }
}

// StartTimeout overrides the default 90s startup patience for the
// websocket-URL read, the websocket dial and the startup watchdogs.
func StartTimeout(d time.Duration) Option {
	return func(c *config) { c.startTimeout = d }
}

// AllocatorOptions appends extra chromedp allocator options after the
// standard flags. A call carrying a func, writer or other reference gets a
// private Chrome.
func AllocatorOptions(opts ...chromedp.ExecAllocatorOption) Option {
	return func(c *config) { c.extra = append(c.extra, opts...) }
}

func newConfig(opts ...Option) config {
	cfg := config{
		windowW:      defaultWindowW,
		windowH:      defaultWindowH,
		timeout:      defaultTimeout,
		startTimeout: defaultStartTimeout,
	}
	for _, o := range opts {
		o(&cfg)
	}
	return cfg
}

// Context opens an isolated window in the test binary's headless Chrome
// and returns its context, with a deadline by default. A tab opened from
// it shares the test's cookies and storage.
func Context(t testing.TB, opts ...Option) context.Context {
	t.Helper()
	cfg := newConfig(opts...)
	var lastErr error
	for range 2 {
		b, err := acquire(cfg)
		if err != nil {
			t.Fatalf("chrome did not start: %v", err)
		}
		ctx, err := openWindow(t, b, cfg)
		if err == nil {
			return ctx
		}
		lastErr = err
		b.retire()
		b.release()
	}
	t.Fatalf("chrome did not open a window: %v", lastErr)
	return nil
}

var openWindowFault func(b *browser) error

func openWindow(t testing.TB, b *browser, cfg config) (context.Context, error) {
	if openWindowFault != nil {
		if err := openWindowFault(b); err != nil {
			return nil, err
		}
	}
	opCtx, opCancel := b.command(context.Background(), cfg.startTimeout)
	defer opCancel()
	bc, err := cdp.Call(opCtx, b.session(), target.CreateBrowserContext, target.CreateBrowserContextParams{})
	if err != nil {
		return nil, fmt.Errorf("create browser context: %w", err)
	}
	dispose := func() error {
		ctx, cancel := b.command(context.Background(), disposeTimeout)
		defer cancel()
		_, err := cdp.Call(ctx, b.session(), target.DisposeBrowserContext, target.DisposeBrowserContextParams{BrowserContextID: bc.BrowserContextID})
		return err
	}
	created, err := cdp.Call(opCtx, b.session(), target.CreateTarget, target.CreateTargetParams{
		URL:              "about:blank",
		BrowserContextID: bc.BrowserContextID,
		NewWindow:        new(true),
		Focus:            new(false),
		Width:            int64(cfg.windowW),
		Height:           int64(cfg.windowH),
	})
	if err != nil {
		_ = dispose()
		return nil, fmt.Errorf("create window: %w", err)
	}
	tab, tabCancel := chromedp.NewContext(b.ctx, chromedp.WithTargetID(created.TargetID))
	chromedp.FromContext(tab).BrowserContextID = bc.BrowserContextID
	attached := make(chan error, 1)
	go func() { attached <- chromedp.Do(tab) }()
	select {
	case err = <-attached:
	case <-b.lost():
		err = errors.New("chrome lost its DevTools connection")
	case <-time.After(cfg.startTimeout):
		err = fmt.Errorf("window did not attach within %v", cfg.startTimeout)
	}
	if err == nil {
		err = fitViewport(tab, cfg)
	}
	if err != nil {
		tabCancel()
		_ = dispose()
		return nil, fmt.Errorf("attach window: %w", err)
	}
	t.Cleanup(func() {
		if err := dispose(); err != nil {
			if b.alive() {
				t.Logf("chromedptest: dispose browser context: %v; replacing the shared Chrome", err)
			}
			b.retire()
		}
		b.release()
	})
	t.Cleanup(tabCancel)
	if cfg.noDeadline {
		return tab, nil
	}
	ctx, cancel := context.WithTimeout(tab, cfg.timeout)
	t.Cleanup(cancel)
	return ctx, nil
}

// fitViewport gives the page the requested size: some Chrome builds lay
// a window's page out smaller than the window.
func fitViewport(tab context.Context, cfg config) error {
	ctx, cancel := context.WithTimeout(tab, cfg.startTimeout)
	defer cancel()
	override := emulation.SetDeviceMetricsOverrideParams{Width: int64(cfg.windowW), Height: int64(cfg.windowH)}
	if _, err := chromedp.Call(ctx, emulation.SetDeviceMetricsOverride, override); err != nil {
		return fmt.Errorf("set viewport: %w", err)
	}
	return nil
}

func (b *browser) command(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(parent, d)
	go func() {
		select {
		case <-b.lost():
			cancel()
		case <-ctx.Done():
		}
	}()
	return ctx, cancel
}

func (b *browser) session() *chromedp.Browser {
	return chromedp.FromContext(b.ctx).Browser
}
