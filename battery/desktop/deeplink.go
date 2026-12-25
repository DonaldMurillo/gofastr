package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
)

// DeepLinkConfig enables deep links for the app.
type DeepLinkConfig struct {
	// Scheme is the URL scheme the app claims ("notes").
	Scheme string

	// OnDeepLink, when set, maps a link to its app path, or returns ok=false to drop it.
	OnDeepLink func(u *url.URL) (path string, ok bool)
}

const (
	maxDeepLinkBytes     = 2048
	maxDeepLinkSchemeLen = 32
	maxQueuedDeepLinks   = 16
)

var reDeepLinkScheme = regexp.MustCompile(`^[a-z][a-z0-9+.-]*$`)

func (c *DeepLinkConfig) validate() error {
	if c == nil {
		return nil
	}
	if c.Scheme == "" {
		return fmt.Errorf("desktop: DeepLink.Scheme is required when Config.DeepLink is set")
	}
	if len(c.Scheme) > maxDeepLinkSchemeLen {
		return fmt.Errorf("desktop: DeepLink.Scheme %q is longer than %d characters", c.Scheme, maxDeepLinkSchemeLen)
	}
	if !reDeepLinkScheme.MatchString(c.Scheme) {
		return fmt.Errorf("desktop: DeepLink.Scheme %q must match %s", c.Scheme, reDeepLinkScheme.String())
	}
	return nil
}

func validateDeepLink(c *DeepLinkConfig) error { return c.validate() }

type deepLinkPayload struct {
	URL  string `json:"url"`
	Path string `json:"path"`
}

func scrubDeepLink(raw string) string {
	const max = 200
	if len(raw) > max {
		raw = raw[:max]
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if r < 0x20 || r == 0x7f {
			r = '?'
		}
		b.WriteRune(r)
	}
	return b.String()
}

type deepLinkQueue struct {
	mu       sync.Mutex
	queued   []deepLinkDelivery
	pending  []deepLinkDelivery
	draining bool
	flushed  bool
}

var deepLinkRouteHook atomic.Pointer[func()]

type deepLinkDelivery struct {
	w         Window // nil until the window is up
	raw, path string
	click     *Notification
}

func (d deepLinkDelivery) logAttr() slog.Attr {
	if d.click != nil {
		return slog.String("notification_path", scrubDeepLink(d.click.Path))
	}
	return slog.String("url", scrubDeepLink(d.raw))
}

func (b *Battery) deepLinkQueueState() *deepLinkQueue {
	return &b.deepLinks
}

func (b *Battery) handleDeepLink(rawURL string) {
	path, ok := b.mapDeepLink(rawURL)
	if !ok {
		return
	}
	b.queueDelivery(deepLinkDelivery{raw: rawURL, path: path})
}

func (b *Battery) queueDelivery(d deepLinkDelivery) {
	q := b.deepLinkQueueState()
	q.mu.Lock()
	w, up := b.Window()
	if hook := deepLinkRouteHook.Load(); hook != nil {
		(*hook)()
	}
	if up && q.flushed {
		d.w = w
		start, dropped := q.pushLocked(d)
		q.mu.Unlock()
		b.startDeepLinkDrain(start, dropped)
		return
	}
	q.queued = append(q.queued, d)
	over := len(q.queued) > maxQueuedDeepLinks
	var dropped deepLinkDelivery
	if over {
		dropped = q.queued[0]
		q.queued = q.queued[1:]
	}
	q.mu.Unlock()
	if over {
		b.logger.Warn("desktop: deep-link queue is full; dropping the oldest link", dropped.logAttr())
	}
}

func (b *Battery) mapDeepLink(rawURL string) (string, bool) {
	cfg := b.cfg.DeepLink
	if cfg == nil {
		b.logger.Warn("desktop: dropping a deep link with deep links off", "url", scrubDeepLink(rawURL))
		return "", false
	}
	if err := validateDeepLink(cfg); err != nil {
		b.logger.Warn("desktop: dropping a deep link with no valid DeepLink config",
			"reason", err.Error(), "url", scrubDeepLink(rawURL))
		return "", false
	}
	if len(rawURL) > maxDeepLinkBytes {
		b.logger.Warn("desktop: dropping a deep link longer than the byte bound",
			"length", len(rawURL), "bound", maxDeepLinkBytes)
		return "", false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		b.logger.Warn("desktop: dropping an unparseable deep link", "url", scrubDeepLink(rawURL))
		return "", false
	}
	if !strings.EqualFold(u.Scheme, cfg.Scheme) {
		b.logger.Warn("desktop: dropping a deep link on a refused scheme", "url", scrubDeepLink(rawURL))
		return "", false
	}
	if u.User != nil {
		b.logger.Warn("desktop: dropping a deep link carrying userinfo", "url", scrubDeepLink(rawURL))
		return "", false
	}
	var path string
	if cfg.OnDeepLink != nil {
		p, ok := cfg.OnDeepLink(u)
		if !ok {
			return "", false
		}
		path = p
	} else {
		path = "/" + u.Host + u.EscapedPath()
		if u.RawQuery != "" {
			path += "?" + u.RawQuery
		}
	}
	if !validNavigatePath(path) {
		b.logger.Warn("desktop: dropping a deep link whose path fails the navigate grammar",
			"url", scrubDeepLink(rawURL), "path", scrubDeepLink(path))
		return "", false
	}
	return path, true
}

func (b *Battery) enqueueDeepLink(d deepLinkDelivery) {
	q := b.deepLinkQueueState()
	q.mu.Lock()
	start, dropped := q.pushLocked(d)
	q.mu.Unlock()
	b.startDeepLinkDrain(start, dropped)
}

func (q *deepLinkQueue) pushLocked(d deepLinkDelivery) (start bool, dropped []deepLinkDelivery) {
	q.pending = append(q.pending, d)
	if len(q.pending) > maxQueuedDeepLinks {
		dropped = append(dropped, q.pending[0])
		q.pending = q.pending[1:]
	}
	start = !q.draining
	q.draining = true
	return start, dropped
}

func (b *Battery) startDeepLinkDrain(start bool, dropped []deepLinkDelivery) {
	for _, d := range dropped {
		b.logger.Warn("desktop: deep-link delivery queue is full; dropping the oldest pending link", d.logAttr())
	}
	if start {
		go b.drainDeepLinks()
	}
}

func (b *Battery) drainDeepLinks() {
	q := b.deepLinkQueueState()
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.draining = false
			q.mu.Unlock()
			return
		}
		d := q.pending[0]
		q.pending = q.pending[1:]
		q.mu.Unlock()
		if d.click != nil {
			b.deliverNotificationClick(d.w, *d.click)
		} else {
			b.deliverDeepLink(d.w, d.raw, d.path)
		}
	}
}

const deepLinkPageWait = 15 * time.Second

// pageRuntimeReady holds until the page can take both halves of a delivery:
// the core runtime's navigate, and the desktop module's _dispatch for the
// deep_link event, which bridge.js loads on demand after the core runtime.
const pageRuntimeReady = "return typeof (window.__gofastr && window.__gofastr.navigate) === 'function' && " +
	"typeof (window.__gofastr.desktop && window.__gofastr.desktop._dispatch) === 'function'"

func (b *Battery) awaitPageRuntime(w Window, lost string) {
	pe, ok := w.(PageEvaluator)
	if !ok {
		return
	}
	deadline := time.Now().Add(deepLinkPageWait)
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		r, err := pe.EvalAsync(ctx, pageRuntimeReady)
		cancel()
		if err == nil && string(r) == "true" {
			return
		}
		if time.Now().After(deadline) {
			missing := "the page's runtime"
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if r, err := pe.EvalAsync(ctx, "return typeof (window.__gofastr && window.__gofastr.navigate) === 'function'"); err == nil && string(r) == "true" {
				missing = "the page's desktop module"
			}
			cancel()
			b.logger.Warn("desktop: "+missing+" did not load in time, so "+lost+" may be lost",
				"waited", deepLinkPageWait.String())
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func (b *Battery) deliverDeepLink(w Window, rawURL, path string) {
	defer func() {
		if v := recover(); v != nil {
			b.logger.Error("desktop: deep-link delivery panicked", "path", path, "panic", textsafe.Recovered(v))
		}
	}()
	if err := w.Focus(); err != nil {
		b.logger.Warn("desktop: focusing the main window for a deep link failed", "error", err.Error())
	}
	b.awaitPageRuntime(w, "the deep_link event")
	b.navigatePage(w, path)
	if err := b.Emit("deep_link", deepLinkPayload{URL: rawURL, Path: path}); err != nil {
		b.logger.Warn("desktop: emitting the deep_link event failed", "error", err.Error())
	}
}

func (b *Battery) navigatePage(w Window, path string) {
	pathJSON, err := json.Marshal(path)
	if err != nil {
		b.logger.Error("desktop: navigate path marshal failed", "error", err.Error())
		return
	}
	js := "window.__gofastr.navigate(" + string(pathJSON) + ")"
	if err := w.Eval(b.inAppJS(js)); err != nil {
		b.logger.Error("desktop: navigate eval failed", "path", scrubDeepLink(path), "error", err.Error())
	}
}

func (b *Battery) flushDeepLinks(w Window) {
	q := b.deepLinkQueueState()
	q.mu.Lock()
	queued := q.queued
	q.queued = nil
	q.flushed = true
	start := false
	var dropped []deepLinkDelivery
	for _, d := range queued {
		d.w = w
		s, over := q.pushLocked(d)
		start = start || s
		dropped = append(dropped, over...)
	}
	q.mu.Unlock()
	b.startDeepLinkDrain(start, dropped)
}
