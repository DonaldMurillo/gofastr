// Package chromedptest boots the headless Chrome behind the repository's
// chromedp-driven tests: one shared Chrome per allocator option set, and
// an isolated BrowserContext and window per Context call.
package chromedptest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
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
	reusable     bool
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
	ctx, _ := ContextWithClose(t, opts...)
	return ctx
}

// ContextWithClose is like [Context] and also returns an idempotent close
// handle that disposes the window early (t.Cleanup still invokes it if unused).
func ContextWithClose(t testing.TB, opts ...Option) (context.Context, func()) {
	t.Helper()
	cfg := newConfig(opts...)
	var lastErr error
	for range 2 {
		b, err := acquire(cfg)
		if err != nil {
			t.Fatalf("chrome did not start: %v", err)
		}
		ctx, closeFn, err := openWindow(t, b, cfg)
		if err == nil {
			return ctx, closeFn
		}
		lastErr = err
		b.retire()
		b.release()
	}
	t.Fatalf("chrome did not open a window: %v", lastErr)
	return nil, func() {}
}

var openWindowFault func(b *browser) error

func openWindow(t testing.TB, b *browser, cfg config) (context.Context, func(), error) {
	if openWindowFault != nil {
		if err := openWindowFault(b); err != nil {
			return nil, nil, err
		}
	}
	if cfg.reusable && !b.isRetired() {
		return openReusableWindow(t, b, cfg)
	}
	slot, err := b.createSlot(cfg)
	if err != nil {
		return nil, nil, err
	}
	ctx := slot.tab
	var cancel context.CancelFunc
	if !cfg.noDeadline {
		ctx, cancel = context.WithTimeout(slot.tab, cfg.timeout)
	}
	closeFn := slotCleanup(t, b, slot, cancel)
	t.Cleanup(closeFn)
	return ctx, closeFn, nil
}

func slotCleanup(t testing.TB, b *browser, slot *windowSlot, cancel context.CancelFunc) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			if cancel != nil {
				cancel()
			}
			if err := b.disposeSlot(slot); err != nil {
				if b.alive() {
					t.Logf("chromedptest: dispose browser context: %v; replacing the shared Chrome", err)
				}
				b.retire()
			}
			b.release()
		})
	}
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
