package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/performance"
	cdruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/browserpath"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

const (
	defaultWidth        = 1024
	defaultHeight       = 768
	defaultSettleDelay  = 35 * time.Millisecond
	defaultStartTimeout = 90 * time.Second
)

// Config configures a headless Chrome [Driver].
type Config struct {
	Origin         string
	AllowedOrigins []string
	Cookies        []*http.Cookie
	Width          int
	Height         int
	SettleDelay    time.Duration
	Extractors     map[string]string
	Context        context.Context
}

// Driver drives a headless Chrome page via chromedp and implements
// temporal.Driver[State, Action].
type Driver struct {
	cfg            Config
	allowedOrigins map[string]bool
	ctx            context.Context
	ownCancel      func()

	mu         sync.Mutex
	exceptions []string
	consoleErr []string
	httpErrs   []HTTPError
	curWidth   int
	curHeight  int
	listened   bool
}

// NewTestDriver creates a [Driver] backed by the test binary's shared Chrome
// pool via chromedptest.Context.
func NewTestDriver(t testing.TB, cfg Config) *Driver {
	t.Helper()
	w, h := resolveDimensions(cfg.Width, cfg.Height)
	if cfg.Context == nil {
		cfg.Context = chromedptest.Context(t, chromedptest.WindowSize(w, h), chromedptest.Timeout(120*time.Second))
	}
	drv, err := NewDriver(cfg)
	if err != nil {
		t.Fatalf("browser.NewTestDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	return drv
}

// NewDriver constructs a [Driver]. When cfg.Context is nil, it boots an
// isolated headless Chrome bounded by chromedptest.StartWithin.
func NewDriver(cfg Config) (*Driver, error) {
	if strings.TrimSpace(cfg.Origin) == "" {
		return nil, errors.New("browser: Origin is required")
	}
	parsed, err := url.Parse(cfg.Origin)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return nil, fmt.Errorf("browser: invalid Origin %q", cfg.Origin)
	}
	w, h := resolveDimensions(cfg.Width, cfg.Height)
	cfg.Width, cfg.Height = w, h
	if cfg.SettleDelay <= 0 {
		cfg.SettleDelay = defaultSettleDelay
	}
	allowed := map[string]bool{originKey(parsed): true}
	for _, raw := range cfg.AllowedOrigins {
		if u, uerr := url.Parse(raw); uerr == nil && u.Scheme != "" && u.Host != "" {
			allowed[originKey(u)] = true
		}
	}
	d := &Driver{
		cfg:            cfg,
		allowedOrigins: allowed,
		ctx:            cfg.Context,
		curWidth:       w,
		curHeight:      h,
	}
	if d.ctx == nil {
		if err := d.startOwnedChrome(w, h); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (d *Driver) startOwnedChrome(w, h int) error {
	opts := append(chromedp.DefaultExecAllocatorOptions[:],
		chromedp.Flag("disable-dev-shm-usage", true),
		chromedp.WindowSize(w, h),
	)
	if bin, ok := browserpath.Find(); ok && bin != "" {
		opts = append(opts, chromedp.ExecPath(bin))
	}
	allocCtx, cancelAlloc := chromedp.NewExecAllocator(context.Background(), opts...)
	bCtx, cancelBrowser := chromedp.NewContext(allocCtx)
	if err := chromedptest.StartWithin(bCtx, defaultStartTimeout); err != nil {
		cancelBrowser()
		cancelAlloc()
		return fmt.Errorf("browser: start chrome: %w", err)
	}
	d.ctx = bCtx
	d.ownCancel = func() {
		cancelBrowser()
		cancelAlloc()
	}
	return nil
}

// Close releases any Chrome process owned by this Driver.
func (d *Driver) Close() error {
	if d.ownCancel != nil {
		d.ownCancel()
		d.ownCancel = nil
	}
	return nil
}

// Init enables CDP observers, injects cookies, navigates to Origin, and
// returns the initial [State].
func (d *Driver) Init(ctx context.Context) (State, error) {
	runCtx, done := d.execCtx(ctx)
	defer done()
	d.attachListeners()
	d.resetBuffers()
	if err := chromedp.Do(runCtx,
		chromedptest.Send(cdruntime.Enable, cdp.Empty{}),
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedptest.Send(performance.Enable, performance.EnableParams{}),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             int64(d.curWidth),
			Height:            int64(d.curHeight),
			DeviceScaleFactor: 1,
		}),
	); err != nil {
		return State{}, fmt.Errorf("browser: enable domains: %w", err)
	}
	if err := d.setCookies(runCtx); err != nil {
		return State{}, err
	}
	if err := chromedp.Do(runCtx, chromedp.Navigate(d.cfg.Origin)); err != nil {
		return State{}, fmt.Errorf("browser: navigate origin: %w", err)
	}
	d.waitSettled(runCtx)
	return d.captureState(runCtx, nil)
}

// Apply performs action in the browser, enforces the allowed-origin boundary,
// waits for document readiness and settle delay, and returns the updated [State].
func (d *Driver) Apply(ctx context.Context, action Action) (State, error) {
	runCtx, done := d.execCtx(ctx)
	defer done()
	if err := d.performAction(runCtx, action); err != nil {
		return State{}, err
	}
	d.waitSettled(runCtx)
	st, err := d.captureState(runCtx, &action)
	if err != nil {
		return State{}, err
	}
	if !d.isAllowedURL(st.URL) {
		if navErr := chromedp.Do(runCtx, chromedp.Navigate(d.cfg.Origin)); navErr == nil {
			d.waitSettled(runCtx)
			return d.captureState(runCtx, &action)
		}
	}
	return st, nil
}

func (d *Driver) waitSettled(ctx context.Context) {
	_ = chromedp.Do(ctx, chromedp.Poll[chromedp.Void](
		`document.readyState === 'complete'`,
		chromedp.WithPollingInterval(15*time.Millisecond),
		chromedp.WithPollingTimeout(3*time.Second),
	))
	if d.cfg.SettleDelay > 0 {
		_ = chromedp.Do(ctx, chromedp.Sleep(d.cfg.SettleDelay))
	}
}

func (d *Driver) execCtx(ctx context.Context) (context.Context, func()) {
	if ctx == nil || ctx.Done() == nil {
		return d.ctx, func() {}
	}
	derived, cancel := context.WithCancel(d.ctx)
	stop := context.AfterFunc(ctx, cancel)
	return derived, func() {
		stop()
		cancel()
	}
}

func (d *Driver) attachListeners() {
	if d.listened {
		return
	}
	d.listened = true
	chromedp.Listen(d.ctx, d.handleEvent)
}

func (d *Driver) handleEvent(ev any) {
	switch e := ev.(type) {
	case *cdruntime.EventExceptionThrown:
		d.recordException(e)
	case *cdruntime.EventConsoleAPICalled:
		d.recordConsole(e)
	case *network.EventResponseReceived:
		d.recordHTTP(e)
	}
}

func (d *Driver) recordException(e *cdruntime.EventExceptionThrown) {
	msg := "uncaught exception"
	if e.ExceptionDetails != nil {
		msg = e.ExceptionDetails.Text
		if e.ExceptionDetails.Exception != nil && e.ExceptionDetails.Exception.Description != "" {
			msg = e.ExceptionDetails.Exception.Description
		}
	}
	d.mu.Lock()
	d.exceptions = append(d.exceptions, msg)
	d.mu.Unlock()
}

func (d *Driver) recordConsole(e *cdruntime.EventConsoleAPICalled) {
	if e.Type != cdruntime.ConsoleAPICalledTypeError {
		return
	}
	parts := make([]string, 0, len(e.Args))
	for _, a := range e.Args {
		if a.Description != "" {
			parts = append(parts, a.Description)
		} else if len(a.Value) > 0 {
			parts = append(parts, string(a.Value))
		}
	}
	d.mu.Lock()
	d.consoleErr = append(d.consoleErr, strings.Join(parts, " "))
	d.mu.Unlock()
}

func (d *Driver) recordHTTP(e *network.EventResponseReceived) {
	if e.Response == nil || e.Response.Status < 400 {
		return
	}
	if !d.isAllowedURL(e.Response.URL) {
		return
	}
	d.mu.Lock()
	d.httpErrs = append(d.httpErrs, HTTPError{URL: e.Response.URL, Status: int(e.Response.Status)})
	d.mu.Unlock()
}

func (d *Driver) resetBuffers() {
	d.mu.Lock()
	d.exceptions = nil
	d.consoleErr = nil
	d.httpErrs = nil
	d.mu.Unlock()
}

func (d *Driver) drainBuffers() (exc []string, cons []string, errs []HTTPError) {
	d.mu.Lock()
	exc, d.exceptions = d.exceptions, nil
	cons, d.consoleErr = d.consoleErr, nil
	errs, d.httpErrs = d.httpErrs, nil
	d.mu.Unlock()
	return exc, cons, errs
}

func (d *Driver) setCookies(ctx context.Context) error {
	for _, c := range d.cfg.Cookies {
		secure, httpOnly := c.Secure, c.HttpOnly
		p := network.SetCookieParams{
			Name:     c.Name,
			Value:    c.Value,
			URL:      d.cfg.Origin,
			Path:     c.Path,
			Domain:   c.Domain,
			Secure:   &secure,
			HTTPOnly: &httpOnly,
		}
		if err := chromedp.Do(ctx, chromedptest.Send(network.SetCookie, p)); err != nil {
			return fmt.Errorf("browser: set cookie %q: %w", c.Name, err)
		}
	}
	return nil
}

func (d *Driver) performAction(ctx context.Context, a Action) error {
	switch a.Kind {
	case ActionClick:
		return d.dispatchClick(ctx, a.X, a.Y)
	case ActionHover:
		return chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: input.DispatchMouseEventTypeMouseMoved, X: a.X, Y: a.Y,
		}))
	case ActionType:
		return chromedp.Do(ctx, chromedptest.Send(input.InsertText, input.InsertTextParams{Text: a.Text}))
	case ActionKey:
		return d.dispatchKey(ctx, a.Key)
	case ActionScroll:
		return d.dispatchScroll(ctx, a.X, a.Y, a.DeltaY)
	case ActionViewport:
		return d.setViewport(ctx, a.Width, a.Height)
	case ActionBack:
		return d.navigateHistory(ctx, -1)
	case ActionForward:
		return d.navigateHistory(ctx, 1)
	case ActionReload:
		return chromedp.Do(ctx, chromedptest.Send(page.Reload, page.ReloadParams{}))
	case ActionWait:
		return chromedp.Do(ctx, chromedp.Sleep(50*time.Millisecond))
	default:
		return fmt.Errorf("browser: unknown action kind %q", a.Kind)
	}
}

type wheelParams struct {
	Type   input.DispatchMouseEventType `json:"type"`
	X      float64                      `json:"x"`
	Y      float64                      `json:"y"`
	DeltaX float64                      `json:"deltaX"`
	DeltaY float64                      `json:"deltaY"`
}

var dispatchWheelCmd = cdp.Command[wheelParams, cdp.Empty]{Method: input.CommandDispatchMouseEvent}

func (d *Driver) dispatchScroll(ctx context.Context, x, y, deltaY float64) error {
	return chromedp.Do(ctx, chromedptest.Send(dispatchWheelCmd, wheelParams{
		Type: input.DispatchMouseEventTypeMouseWheel, X: x, Y: y, DeltaX: 0, DeltaY: deltaY,
	}))
}

func (d *Driver) dispatchClick(ctx context.Context, x, y float64) error {
	return chromedp.Do(ctx,
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: input.DispatchMouseEventTypeMouseMoved, X: x, Y: y,
		}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: input.DispatchMouseEventTypeMousePressed, X: x, Y: y,
			Button: input.MouseButtonLeft, Buttons: 1, ClickCount: 1,
		}),
		chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: input.DispatchMouseEventTypeMouseReleased, X: x, Y: y,
			Button: input.MouseButtonLeft, Buttons: 0, ClickCount: 1,
		}),
	)
}

func (d *Driver) dispatchKey(ctx context.Context, key string) error {
	if key == "Enter" {
		return chromedp.Do(ctx, chromedptest.PressEnter())
	}
	code := keyCodeFor(key)
	down := input.DispatchKeyEventParams{
		Type: input.DispatchKeyEventTypeKeyDown, Key: key, Code: key, WindowsVirtualKeyCode: code,
	}
	up := input.DispatchKeyEventParams{
		Type: input.DispatchKeyEventTypeKeyUp, Key: key, Code: key, WindowsVirtualKeyCode: code,
	}
	return chromedp.Do(ctx,
		chromedptest.Send(input.DispatchKeyEvent, down),
		chromedptest.Send(input.DispatchKeyEvent, up),
	)
}

func keyCodeFor(key string) int64 {
	switch key {
	case "Escape":
		return 27
	case "Tab":
		return 9
	case "Backspace":
		return 8
	case "ArrowDown":
		return 40
	case "ArrowUp":
		return 38
	default:
		return 0
	}
}

func (d *Driver) setViewport(ctx context.Context, w, h int) error {
	if w <= 0 {
		w = d.curWidth
	}
	if h <= 0 {
		h = d.curHeight
	}
	err := chromedp.Do(ctx, chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
		Width: int64(w), Height: int64(h), DeviceScaleFactor: 1,
	}))
	if err == nil {
		d.curWidth, d.curHeight = w, h
	}
	return err
}

func (d *Driver) navigateHistory(ctx context.Context, delta int) error {
	var hist page.GetNavigationHistoryResult
	err := chromedp.Do(ctx, func(c context.Context, t *chromedp.Target) (chromedp.Void, error) {
		var cerr error
		hist, cerr = cdp.Call(c, t, page.GetNavigationHistory, cdp.Empty{})
		return chromedp.Void{}, cerr
	})
	if err != nil {
		return err
	}
	target := int(hist.CurrentIndex) + delta
	if target < 0 || target >= len(hist.Entries) {
		return nil
	}
	return chromedp.Do(ctx, chromedptest.Send(page.NavigateToHistoryEntry, page.NavigateToHistoryEntryParams{
		EntryID: hist.Entries[target].ID,
	}))
}

type domSnapshot struct {
	URL                   string         `json:"url"`
	Path                  string         `json:"path"`
	ContentType           string         `json:"contentType"`
	Title                 string         `json:"title"`
	TimeOrigin            float64        `json:"timeOrigin"`
	HasRuntimeScript      bool           `json:"hasRuntimeScript"`
	RuntimeLoaded         bool           `json:"runtimeLoaded"`
	DoubleAssertiveAlerts int            `json:"doubleAssertiveAlerts"`
	OverflowPx            int            `json:"overflowPx"`
	ViewportWidth         int            `json:"viewportWidth"`
	ViewportHeight        int            `json:"viewportHeight"`
	ScrollHeight          int            `json:"scrollHeight"`
	ScrollY               int            `json:"scrollY"`
	HasFocusedInput       bool           `json:"hasFocusedInput"`
	ClickTargets          []Target       `json:"clickTargets"`
	HoverTargets          []Target       `json:"hoverTargets"`
	MediaWidths           []int          `json:"mediaWidths"`
	Custom                map[string]any `json:"custom"`
}

func (d *Driver) captureState(ctx context.Context, lastAction *Action) (State, error) {
	var snap domSnapshot
	var metrics performance.GetMetricsResult
	var hist page.GetNavigationHistoryResult

	js := d.buildSnapshotJS()
	err := chromedp.Do(ctx,
		chromedptest.EvalInto(js, &snap),
		func(c context.Context, t *chromedp.Target) (chromedp.Void, error) {
			var cerr error
			metrics, cerr = cdp.Call(c, t, performance.GetMetrics, cdp.Empty{})
			return chromedp.Void{}, cerr
		},
		func(c context.Context, t *chromedp.Target) (chromedp.Void, error) {
			var cerr error
			hist, cerr = cdp.Call(c, t, page.GetNavigationHistory, cdp.Empty{})
			return chromedp.Void{}, cerr
		},
	)
	if err != nil {
		return State{}, fmt.Errorf("browser: capture state: %w", err)
	}

	exc, cons, httpErrs := d.drainBuffers()
	st := State{
		URL:                   snap.URL,
		Path:                  snap.Path,
		ContentType:           snap.ContentType,
		Title:                 snap.Title,
		TimeOrigin:            snap.TimeOrigin,
		HasRuntimeScript:      snap.HasRuntimeScript,
		RuntimeLoaded:         snap.RuntimeLoaded,
		DoubleAssertiveAlerts: snap.DoubleAssertiveAlerts,
		OverflowPx:            snap.OverflowPx,
		ViewportWidth:         snap.ViewportWidth,
		ViewportHeight:        snap.ViewportHeight,
		ScrollHeight:          snap.ScrollHeight,
		ScrollY:               snap.ScrollY,
		HasFocusedInput:       snap.HasFocusedInput,
		BackCount:             int(hist.CurrentIndex),
		ForwardCount:          max(0, len(hist.Entries)-1-int(hist.CurrentIndex)),
		UncaughtExceptions:    exc,
		ConsoleErrors:         cons,
		HTTPErrors:            httpErrs,
		ClickTargets:          d.filterAllowedTargets(snap.ClickTargets),
		HoverTargets:          snap.HoverTargets,
		MediaWidths:           snap.MediaWidths,
		LastAction:            lastAction,
		Custom:                snap.Custom,
	}
	applyMetrics(&st, metrics.Metrics)
	return st, nil
}

func applyMetrics(st *State, metrics []*performance.Metric) {
	for _, m := range metrics {
		switch m.Name {
		case "Nodes":
			st.DOMNodes = int(m.Value)
		case "JSEventListeners":
			st.JSEventListeners = int(m.Value)
		case "JSHeapUsedSize":
			st.JSHeapUsed = m.Value
		}
	}
}

func (d *Driver) filterAllowedTargets(in []Target) []Target {
	out := make([]Target, 0, len(in))
	for _, t := range in {
		if t.Href == "" || d.isAllowedURL(t.Href) {
			out = append(out, t)
		}
	}
	return out
}

func (d *Driver) isAllowedURL(raw string) bool {
	if raw == "" || strings.HasPrefix(raw, "about:") {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme == "" {
		return true
	}
	return d.allowedOrigins[originKey(u)]
}

func originKey(u *url.URL) string {
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func resolveDimensions(w, h int) (int, int) {
	if w <= 0 {
		w = defaultWidth
	}
	if h <= 0 {
		h = defaultHeight
	}
	return w, h
}

func (d *Driver) buildSnapshotJS() string {
	extJSON := "{}"
	if len(d.cfg.Extractors) > 0 {
		if b, err := json.Marshal(d.cfg.Extractors); err == nil {
			extJSON = string(b)
		}
	}
	return fmt.Sprintf(snapshotJSTemplate, extJSON)
}

const snapshotJSTemplate = `(() => {
  const doc = document;
  const win = window;
  const vw = win.innerWidth || 0;
  const vh = win.innerHeight || 0;
  const docEl = doc.documentElement;
  const overflowPx = docEl ? Math.max(0, Math.round(docEl.scrollWidth - vw)) : 0;
  const scrollHeight = docEl ? Math.round(docEl.scrollHeight) : 0;

  function hitVisible(el) {
    const r = el.getBoundingClientRect();
    if (r.width < 2 || r.height < 2) return null;
    const x = r.left + r.width / 2;
    const y = r.top + r.height / 2;
    if (x < 1 || y < 1 || x >= vw - 1 || y >= vh - 1) return null;
    const hit = doc.elementFromPoint(x, y);
    if (!hit || (hit !== el && !el.contains(hit) && !hit.contains(el))) return null;
    return { x: Math.round(x * 10) / 10, y: Math.round(y * 10) / 10 };
  }

  const clickTargets = [];
  const clickEls = doc.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]), textarea:not([disabled]), select:not([disabled]), summary, [role="button"]:not([aria-disabled="true"]), [role="link"], [data-cui-open], [data-cui-action]');
  for (const el of clickEls) {
    if (clickTargets.length >= 60) break;
    if (el.tagName === 'A') {
      const target = (el.getAttribute('target') || '').toLowerCase();
      if (target === '_blank' || el.hasAttribute('download')) continue;
      const rawHref = (el.getAttribute('href') || '').trim();
      if (!rawHref || rawHref.startsWith('mailto:') || rawHref.startsWith('tel:') || rawHref.startsWith('javascript:')) continue;
    }
    const pt = hitVisible(el);
    if (!pt) continue;
    const label = ((el.getAttribute('aria-label') || el.textContent || el.getAttribute('name') || el.getAttribute('placeholder') || '').replace(/\s+/g, ' ').trim()).slice(0, 64);
    clickTargets.push({
      tag: el.tagName.toLowerCase(),
      label,
      href: el.tagName === 'A' ? el.href : '',
      x: pt.x,
      y: pt.y
    });
  }

  const hoverTargets = [];
  for (const el of doc.querySelectorAll('summary, [aria-haspopup]')) {
    if (hoverTargets.length >= 20) break;
    const pt = hitVisible(el);
    if (!pt) continue;
    hoverTargets.push({
      tag: el.tagName.toLowerCase(),
      label: ((el.getAttribute('aria-label') || el.textContent || '').replace(/\s+/g, ' ').trim()).slice(0, 64),
      x: pt.x,
      y: pt.y
    });
  }

  const mediaSet = new Set();
  const rePx = /(?:min|max)-width\s*:\s*(\d+)px/g;
  for (const sheet of Array.from(doc.styleSheets || [])) {
    let rules;
    try { rules = sheet.cssRules; } catch (_) { continue; }
    if (!rules) continue;
    for (const rule of Array.from(rules)) {
      if (!rule.media || !rule.media.mediaText) continue;
      let m;
      while ((m = rePx.exec(rule.media.mediaText)) !== null) {
        const px = parseInt(m[1], 10);
        if (px >= 360 && px <= 1440) mediaSet.add(px);
      }
    }
  }

  const ae = doc.activeElement;
  const hasFocusedInput = !!(ae && (ae.tagName === 'TEXTAREA' || (ae.tagName === 'INPUT' && !['checkbox','radio','submit','button','reset','file','hidden'].includes((ae.type || '').toLowerCase()))));

  const custom = {};
  const extractors = %s;
  for (const [k, expr] of Object.entries(extractors)) {
    try { custom[k] = (0, eval)('(' + expr + ')'); } catch (e) { custom[k] = { error: String(e) }; }
  }

  return {
    url: win.location.href,
    path: win.location.pathname,
    contentType: doc.contentType || '',
    title: (doc.title || '').trim(),
    timeOrigin: win.performance ? win.performance.timeOrigin : 0,
    hasRuntimeScript: doc.querySelector('script[src*="/__gofastr/runtime.js"]') !== null,
    runtimeLoaded: typeof win.__gofastr === 'object' && win.__gofastr !== null,
    doubleAssertiveAlerts: doc.querySelectorAll('[role="alert"][aria-live="assertive"]').length,
    overflowPx,
    viewportWidth: vw,
    viewportHeight: vh,
    scrollHeight,
    scrollY: Math.round(win.scrollY || 0),
    hasFocusedInput,
    clickTargets,
    hoverTargets,
    mediaWidths: Array.from(mediaSet).sort((a, b) => a - b),
    custom
  };
})()`
