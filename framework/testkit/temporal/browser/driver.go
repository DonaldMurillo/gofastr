package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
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
	listenCancel   context.CancelFunc
	attachMu       sync.Mutex

	mu         sync.Mutex
	exceptions []string
	consoleErr []string
	httpErrs   []HTTPError
	curWidth   int
	curHeight  int
	listened   bool
}

// NewTestDriver creates a [Driver] backed by the test binary's shared Chrome
// pool via chromedptest.ContextWithClose.
func NewTestDriver(t testing.TB, cfg Config) *Driver {
	t.Helper()
	w, h := resolveDimensions(cfg.Width, cfg.Height)
	var ownClose func()
	if cfg.Context == nil {
		cfg.Context, ownClose = chromedptest.ContextWithClose(t, chromedptest.WindowSize(w, h), chromedptest.Timeout(120*time.Second))
	}
	drv, err := NewDriver(cfg)
	if err != nil {
		if ownClose != nil {
			ownClose()
		}
		t.Fatalf("browser.NewTestDriver: %v", err)
	}
	if ownClose != nil {
		drv.ownCancel = ownClose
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
		chromedp.WSURLReadTimeout(defaultStartTimeout),
		chromedp.StartTimeout(defaultStartTimeout),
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

// Close detaches event listeners and releases any browser context owned by
// this Driver.
func (d *Driver) Close() error {
	d.mu.Lock()
	cancelListen := d.listenCancel
	d.listenCancel = nil
	d.listened = false
	cancelOwn := d.ownCancel
	d.ownCancel = nil
	d.mu.Unlock()
	if cancelListen != nil {
		cancelListen()
	}
	if cancelOwn != nil {
		cancelOwn()
	}
	return nil
}

// Init enables CDP observers, injects cookies, navigates to Origin, and
// returns the initial [State].
func (d *Driver) Init(ctx context.Context) (State, error) {
	if ctx != nil && ctx.Err() != nil {
		return State{}, ctx.Err()
	}
	if err := d.attachListeners(ctx); err != nil {
		return State{}, err
	}
	runCtx, done := d.execCtx(ctx)
	defer done()
	d.resetBuffers()
	d.mu.Lock()
	d.curWidth, d.curHeight = d.cfg.Width, d.cfg.Height
	w, h := d.curWidth, d.curHeight
	d.mu.Unlock()
	if err := chromedp.Do(runCtx,
		chromedptest.Send(cdruntime.Enable, cdp.Empty{}),
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedptest.Send(performance.Enable, performance.EnableParams{}),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             int64(w),
			Height:            int64(h),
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
	if err := d.waitSettled(runCtx); err != nil {
		return State{}, err
	}
	_ = chromedp.Do(runCtx, chromedptest.Send(page.ResetNavigationHistory, cdp.Empty{}))
	st, err := d.captureState(runCtx, nil)
	if err != nil {
		return State{}, err
	}
	if !d.isAllowedURL(st.URL) {
		return State{}, fmt.Errorf("browser: origin redirected outside allowed origins to %q", st.URL)
	}
	return st, nil
}

// Apply performs action in the browser, enforces the allowed-origin boundary,
// waits for document readiness and settle delay, and returns the updated [State].
func (d *Driver) Apply(ctx context.Context, action Action) (State, error) {
	if ctx != nil && ctx.Err() != nil {
		return State{}, ctx.Err()
	}
	runCtx, done := d.execCtx(ctx)
	defer done()
	if err := d.performAction(runCtx, action); err != nil {
		return State{}, err
	}
	if err := d.waitSettled(runCtx); err != nil {
		return State{}, err
	}
	st, err := d.captureState(runCtx, &action)
	if err != nil {
		return State{}, err
	}
	if !d.isAllowedURL(st.URL) {
		return d.recoverOffOrigin(runCtx, st, &action)
	}
	return st, nil
}

func (d *Driver) recoverOffOrigin(runCtx context.Context, prior State, action *Action) (State, error) {
	if err := chromedp.Do(runCtx, chromedp.Navigate(d.cfg.Origin)); err != nil {
		return State{}, fmt.Errorf("browser: recover from off-origin %q: %w", prior.URL, err)
	}
	if err := d.waitSettled(runCtx); err != nil {
		return State{}, err
	}
	recovered, err := d.captureState(runCtx, action)
	if err != nil {
		return State{}, err
	}
	if !d.isAllowedURL(recovered.URL) {
		return State{}, fmt.Errorf("browser: recovery redirected outside allowed origins to %q", recovered.URL)
	}
	recovered.RecoveredOffOrigin = true
	recovered.UncaughtExceptions = append(prior.UncaughtExceptions, recovered.UncaughtExceptions...)
	recovered.ConsoleErrors = append(prior.ConsoleErrors, recovered.ConsoleErrors...)
	recovered.HTTPErrors = append(prior.HTTPErrors, recovered.HTTPErrors...)
	return recovered, nil
}

func (d *Driver) waitSettled(ctx context.Context) error {
	if d.cfg.SettleDelay > 0 {
		if err := chromedp.Do(ctx, chromedp.Sleep(d.cfg.SettleDelay)); err != nil {
			return fmt.Errorf("browser: settle sleep: %w", err)
		}
	}
	deadline := time.Now().Add(3 * time.Second)
	pollCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	for {
		remaining := time.Until(deadline)
		if remaining < time.Millisecond {
			return errors.New("browser: wait readyState complete: timed out")
		}
		err := chromedp.Do(pollCtx, chromedp.Poll[chromedp.Void](
			`document.readyState === 'complete'`,
			chromedp.WithPollingInterval(15*time.Millisecond),
			chromedp.WithPollingTimeout(remaining),
		))
		if err == nil {
			return nil
		}
		if ctx.Err() != nil || !isTransientNavContextErr(err) {
			return fmt.Errorf("browser: wait readyState complete: %w", err)
		}
		if sleepErr := chromedp.Do(pollCtx, chromedp.Sleep(25*time.Millisecond)); sleepErr != nil {
			return fmt.Errorf("browser: wait readyState complete: %w", sleepErr)
		}
	}
}

func isTransientNavContextErr(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "Cannot find context with specified id") ||
		strings.Contains(msg, "Execution context was destroyed") ||
		strings.Contains(msg, "Inspected target navigated")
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

func (d *Driver) attachListeners(callerCtx context.Context) error {
	d.attachMu.Lock()
	defer d.attachMu.Unlock()
	d.mu.Lock()
	already := d.listened
	d.mu.Unlock()
	if already {
		return nil
	}
	if err := d.ensureTargetReady(callerCtx); err != nil {
		return err
	}
	listenCtx, cancel := context.WithCancel(d.ctx)
	if err := chromedp.Listen(listenCtx, d.handleEvent); err != nil {
		cancel()
		return fmt.Errorf("browser: listen target: %w", err)
	}
	d.mu.Lock()
	d.listened = true
	d.listenCancel = cancel
	d.mu.Unlock()
	return nil
}

// ensureTargetReady attaches d.ctx's target on d.ctx itself (never a temporary
// child context whose cancellation would tear down a caller-owned browser)
// while respecting callerCtx cancellation.
func (d *Driver) ensureTargetReady(callerCtx context.Context) error {
	if callerCtx == nil || callerCtx.Done() == nil {
		if err := chromedp.Do(d.ctx); err != nil {
			return fmt.Errorf("browser: attach target: %w", err)
		}
		return nil
	}
	if err := callerCtx.Err(); err != nil {
		return err
	}
	done := make(chan error, 1)
	go func() {
		done <- chromedp.Do(d.ctx)
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("browser: attach target: %w", err)
		}
		return nil
	case <-callerCtx.Done():
		return callerCtx.Err()
	}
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
	case ActionSubmitForm:
		return d.dispatchSubmitForm(ctx, a.FormIndex, a.FormValues)
	default:
		return fmt.Errorf("browser: unknown action kind %q", a.Kind)
	}
}

func (d *Driver) dispatchSubmitForm(ctx context.Context, formIdx int, values map[string]string) error {
	if values == nil {
		values = map[string]string{}
	}
	payload, err := json.Marshal(values)
	if err != nil {
		return err
	}
	js := fmt.Sprintf(`(() => {
		const forms = Array.from(document.querySelectorAll('form'));
		const form = forms[%d];
		if (!form) return false;
		const vals = %s || {};
		for (const [name, val] of Object.entries(vals)) {
			const el = form.elements.namedItem(name);
			if (!el) continue;
			const nodes = el instanceof RadioNodeList ? Array.from(el) : [el];
			const active = nodes.filter(n => n && !n.disabled && (n.type || '').toLowerCase() !== 'hidden');
			if (active.length === 0) continue;
			const first = active[0];
			if (first.tagName === 'SELECT') {
				const opts = Array.from(first.options);
				const explicit = val !== '' ? opts.find(o => !o.disabled && o.value === val) : null;
				const fallback = explicit || opts.find(o => !o.disabled && o.value !== '');
				if (fallback) first.value = fallback.value;
			} else if ((first.type || '').toLowerCase() === 'radio') {
				const chosen = (val !== '' ? active.find(n => n.value === val) : null) || active[0];
				chosen.checked = true;
				chosen.dispatchEvent(new Event('input', { bubbles: true }));
				chosen.dispatchEvent(new Event('change', { bubbles: true }));
				continue;
			} else if ((first.type || '').toLowerCase() === 'checkbox') {
				first.checked = val === 'true' || val === '1';
			} else {
				first.focus();
				first.value = val;
			}
			first.dispatchEvent(new Event('input', { bubbles: true }));
			first.dispatchEvent(new Event('change', { bubbles: true }));
		}
		const btn = form.querySelector('button[type="submit"]:not([disabled]), input[type="submit"]:not([disabled]), button:not([type]):not([disabled])');
		if (btn) { btn.click(); return true; }
		const disabledSubmit = form.querySelector('button[type="submit"][disabled], input[type="submit"][disabled], button:not([type])[disabled]');
		if (disabledSubmit) return false;
		if (typeof form.requestSubmit === 'function') { form.requestSubmit(); return true; }
		return false;
	})()`, formIdx, string(payload))
	return chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](js))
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
	LiveDOMNodes          int            `json:"liveDomNodes"`
	ClickTargets          []Target       `json:"clickTargets"`
	HoverTargets          []Target       `json:"hoverTargets"`
	FormTargets           []FormTarget   `json:"formTargets"`
	MediaWidths           []int          `json:"mediaWidths"`
	Custom                map[string]any `json:"custom"`
}

func (d *Driver) captureState(ctx context.Context, lastAction *Action) (State, error) {
	var (
		snap    domSnapshot
		metrics performance.GetMetricsResult
		hist    page.GetNavigationHistoryResult
		err     error
	)
	js := d.buildSnapshotJS()
	for attempt := range 3 {
		err = d.evalSnapshot(ctx, js, &snap, &metrics, &hist)
		if err == nil {
			break
		}
		if ctx.Err() != nil || !isTransientNavContextErr(err) || attempt == 2 {
			return State{}, fmt.Errorf("browser: capture state: %w", err)
		}
		if waitErr := d.waitSettled(ctx); waitErr != nil {
			return State{}, waitErr
		}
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
		LiveDOMNodes:          snap.LiveDOMNodes,
		BackCount:             int(hist.CurrentIndex),
		ForwardCount:          max(0, len(hist.Entries)-1-int(hist.CurrentIndex)),
		UncaughtExceptions:    exc,
		ConsoleErrors:         cons,
		HTTPErrors:            httpErrs,
		ClickTargets:          d.filterAllowedTargets(snap.ClickTargets),
		HoverTargets:          snap.HoverTargets,
		FormTargets:           d.filterAllowedForms(snap.FormTargets),
		MediaWidths:           snap.MediaWidths,
		LastAction:            lastAction,
		Custom:                snap.Custom,
	}
	applyMetrics(&st, metrics.Metrics)
	return st, nil
}

func (d *Driver) evalSnapshot(
	ctx context.Context,
	js string,
	snap *domSnapshot,
	metrics *performance.GetMetricsResult,
	hist *page.GetNavigationHistoryResult,
) error {
	return chromedp.Do(ctx,
		chromedptest.EvalInto(js, snap),
		func(c context.Context, t *chromedp.Target) (chromedp.Void, error) {
			var cerr error
			*metrics, cerr = cdp.Call(c, t, performance.GetMetrics, cdp.Empty{})
			return chromedp.Void{}, cerr
		},
		func(c context.Context, t *chromedp.Target) (chromedp.Void, error) {
			var cerr error
			*hist, cerr = cdp.Call(c, t, page.GetNavigationHistory, cdp.Empty{})
			return chromedp.Void{}, cerr
		},
	)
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

func (d *Driver) filterAllowedForms(in []FormTarget) []FormTarget {
	out := make([]FormTarget, 0, len(in))
	for _, f := range in {
		if f.Action == "" || d.isAllowedURL(f.Action) {
			out = append(out, f)
		}
	}
	return out
}

func (d *Driver) isAllowedURL(raw string) bool {
	if raw == "" {
		return true
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	if u.Scheme == "" {
		return u.Host == ""
	}
	return d.allowedOrigins[originKey(u)]
}

func originKey(u *url.URL) string {
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		return scheme + "://" + net.JoinHostPort(host, port)
	}
	if strings.Contains(host, ":") {
		return scheme + "://[" + host + "]"
	}
	return scheme + "://" + host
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
    if (!hit || (hit !== el && !el.contains(hit))) return null;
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
  const rootFontPx = docEl ? (parseFloat(win.getComputedStyle(docEl).fontSize) || 16) : 16;
  const reWidthRight = /(?:(?:min|max)-width\s*:\s*|width\s*(?:<=|>=|<|>)\s*)(\d+(?:\.\d+)?)(px|rem|em)/gi;
  const reWidthLeft = /(\d+(?:\.\d+)?)(px|rem|em)\s*(?:<=|>=|<|>)\s*(?=width\b)/gi;
  function addWidth(val, unit) {
    const num = parseFloat(val);
    if (!Number.isFinite(num)) return;
    const px = Math.round(unit.toLowerCase() === 'px' ? num : num * rootFontPx);
    if (px >= 360 && px <= 1440) mediaSet.add(px);
  }
  function scanMediaText(text) {
    if (!text) return;
    for (const re of [reWidthRight, reWidthLeft]) {
      re.lastIndex = 0;
      let m;
      while ((m = re.exec(text)) !== null) {
        addWidth(m[1], m[2]);
      }
    }
  }
  const visitedSheets = new Set();
  function scanSheet(sheet) {
    if (!sheet || visitedSheets.has(sheet)) return;
    visitedSheets.add(sheet);
    if (sheet.media && sheet.media.mediaText) scanMediaText(sheet.media.mediaText);
    let rules;
    try { rules = sheet.cssRules; } catch (_) { return; }
    scanRules(rules);
  }
  function scanRules(rules) {
    if (!rules) return;
    for (const rule of Array.from(rules)) {
      if (rule.media && rule.media.mediaText) scanMediaText(rule.media.mediaText);
      if (rule.styleSheet) scanSheet(rule.styleSheet);
      if (rule.cssRules) scanRules(rule.cssRules);
    }
  }
  for (const sheet of Array.from(doc.styleSheets || [])) {
    scanSheet(sheet);
  }

  const formTargets = [];
  const allForms = Array.from(doc.querySelectorAll('form'));
  for (let i = 0; i < allForms.length && formTargets.length < 10; i++) {
    const form = allForms[i];
    const r = form.getBoundingClientRect();
    if (r.width < 2 || r.height < 2) continue;
    if ((form.getAttribute('target') || '').toLowerCase() === '_blank') continue;
    const rawAction = (form.getAttribute('action') || '').trim();
    if (rawAction.toLowerCase().includes('/logout')) continue;
    let action = rawAction;
    if (rawAction) {
      try { action = new URL(rawAction, win.location.href).href; } catch (_) { continue; }
    }
    const submitBtn = form.querySelector('button[type="submit"]:not([disabled]), input[type="submit"]:not([disabled]), button:not([type]):not([disabled])');
    if (!submitBtn) continue;
    const fields = [];
    const seen = new Set();
    for (const el of Array.from(form.elements || [])) {
      const name = (el.getAttribute && el.getAttribute('name')) || '';
      if (!name || name === '_csrf' || seen.has(name) || el.disabled) continue;
      const t = (el.type || el.tagName || '').toLowerCase();
      if (t === 'hidden' || t === 'submit' || t === 'button' || t === 'reset' || t === 'file') continue;
      seen.add(name);
      fields.push({ name, type: t, required: !!el.required });
    }
    if (fields.length === 0) continue;
    const label = ((submitBtn.getAttribute('aria-label') || submitBtn.textContent || rawAction || 'form').replace(/\s+/g, ' ').trim()).slice(0, 64);
    formTargets.push({ index: i, action, method: (form.getAttribute('method') || 'get').toLowerCase(), label, fields });
  }

  const ae = doc.activeElement;
  const hasFocusedInput = !!(ae && (ae.tagName === 'TEXTAREA' || (ae.tagName === 'INPUT' && !['checkbox','radio','submit','button','reset','file','hidden'].includes((ae.type || '').toLowerCase()))));

  const custom = {};
  const extractors = %s;
  for (const [k, expr] of Object.entries(extractors)) {
    try {
      const val = (0, eval)('(' + expr + ')');
      custom[k] = val === undefined ? null : JSON.parse(JSON.stringify(val));
    } catch (e) {
      custom[k] = { error: String(e) };
    }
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
    liveDomNodes: doc.querySelectorAll('*').length,
    clickTargets,
    hoverTargets,
    formTargets,
    mediaWidths: Array.from(mediaSet).sort((a, b) => a - b),
    custom
  };
})()`
