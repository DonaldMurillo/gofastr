package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"slices"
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
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

const (
	defaultWidth        = 1024
	defaultHeight       = 768
	defaultSettleDelay  = 35 * time.Millisecond
	defaultStartTimeout = 90 * time.Second
	maxBufferedEvents   = 256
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

type attachFlight struct {
	done chan struct{}
	err  error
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
	targetReady    bool
	attachInFlight *attachFlight

	listenMu sync.Mutex

	mu               sync.Mutex
	closed           bool
	mainFrameID      cdp.FrameID
	mainFrameLoading bool
	exceptions       []string
	consoleErr       []string
	httpErrs         []HTTPError
	curWidth         int
	curHeight        int
	listened         bool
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
	opts := append(slices.Clone(chromedp.DefaultExecAllocatorOptions[:]),
		chromedp.Flag("headless", true),
		chromedp.Flag("disable-gpu", true),
		chromedp.Flag("no-sandbox", true),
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
	d.closed = true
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
	var frameTree page.GetFrameTreeResult
	if err := chromedp.Do(runCtx,
		chromedptest.Send(page.Enable, page.EnableParams{}),
		chromedptest.Send(cdruntime.Enable, cdp.Empty{}),
		chromedptest.Send(network.Enable, network.EnableParams{}),
		chromedptest.Send(performance.Enable, performance.EnableParams{}),
		chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             int64(w),
			Height:            int64(h),
			DeviceScaleFactor: 1,
		}),
		func(c context.Context, t *chromedp.Target) (chromedp.Void, error) {
			var cerr error
			frameTree, cerr = cdp.Call(c, t, page.GetFrameTree, cdp.Empty{})
			return chromedp.Void{}, cerr
		},
	); err != nil {
		return State{}, fmt.Errorf("browser: enable domains: %w", err)
	}
	if frameTree.FrameTree != nil && frameTree.FrameTree.Frame != nil {
		d.mu.Lock()
		d.mainFrameID = frameTree.FrameTree.Frame.ID
		d.mainFrameLoading = false
		d.mu.Unlock()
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
	if err := d.checkAttachNeeded(); err != nil {
		return State{}, err
	}
	runCtx, done := d.execCtx(ctx)
	defer done()
	dispatched, err := d.performAction(runCtx, action)
	if err != nil {
		return State{}, err
	}
	if err := d.waitSettled(runCtx); err != nil {
		return State{}, err
	}
	st, err := d.captureState(runCtx, &action)
	if err != nil {
		return State{}, err
	}
	st.FormDispatched = dispatched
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
	_ = chromedp.Do(runCtx, chromedptest.Send(page.ResetNavigationHistory, cdp.Empty{}))
	recovered, err := d.captureState(runCtx, action)
	if err != nil {
		return State{}, err
	}
	if !d.isAllowedURL(recovered.URL) {
		return State{}, fmt.Errorf("browser: recovery redirected outside allowed origins to %q", recovered.URL)
	}
	recovered.RecoveredOffOrigin = true
	recovered.FormDispatched = prior.FormDispatched
	recovered.UncaughtExceptions = append(prior.UncaughtExceptions, recovered.UncaughtExceptions...)
	recovered.ConsoleErrors = append(prior.ConsoleErrors, recovered.ConsoleErrors...)
	recovered.HTTPErrors = append(prior.HTTPErrors, recovered.HTTPErrors...)
	return recovered, nil
}

const settleReadyExpr = `document.readyState === 'complete' && !!document.documentElement && document.documentElement.getAttribute('aria-busy') !== 'true' && !document.querySelector('form[aria-busy="true"]')`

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
		done, err := d.waitSettledStep(ctx, pollCtx, deadline)
		if err != nil {
			return err
		}
		if done {
			return nil
		}
	}
}

func (d *Driver) waitSettledStep(ctx, pollCtx context.Context, deadline time.Time) (bool, error) {
	remaining := time.Until(deadline)
	if remaining < time.Millisecond {
		return false, errors.New("browser: wait readyState complete: timed out")
	}
	if d.hasLoadingFrames() {
		if err := chromedp.Do(pollCtx, chromedp.Sleep(15*time.Millisecond)); err != nil {
			return false, fmt.Errorf("browser: wait readyState complete: %w", err)
		}
		return false, nil
	}
	err := d.pollPageSettled(pollCtx, remaining)
	if err == nil && !d.hasLoadingFrames() {
		return true, nil
	}
	if err != nil && (ctx.Err() != nil || !isTransientNavContextErr(err)) {
		return false, fmt.Errorf("browser: wait readyState complete: %w", err)
	}
	if sleepErr := chromedp.Do(pollCtx, chromedp.Sleep(25*time.Millisecond)); sleepErr != nil {
		return false, fmt.Errorf("browser: wait readyState complete: %w", sleepErr)
	}
	return false, nil
}

func (d *Driver) pollPageSettled(pollCtx context.Context, remaining time.Duration) error {
	return chromedp.Do(pollCtx, chromedp.Poll[chromedp.Void](
		settleReadyExpr,
		chromedp.WithPollingInterval(15*time.Millisecond),
		chromedp.WithPollingTimeout(remaining),
	))
}

func (d *Driver) hasLoadingFrames() bool {
	d.mu.Lock()
	loading := d.mainFrameLoading
	d.mu.Unlock()
	return loading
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
	if err := d.checkAttachNeeded(); err != nil {
		return err
	}
	if err := d.ensureTargetReady(callerCtx); err != nil {
		return err
	}
	d.listenMu.Lock()
	defer d.listenMu.Unlock()
	d.mu.Lock()
	closed, already := d.closed, d.listened
	d.mu.Unlock()
	if closed {
		return errors.New("browser: driver closed")
	}
	if already {
		return nil
	}
	listenCtx, cancel := context.WithCancel(d.ctx)
	if err := chromedp.Listen(listenCtx, func(ev any) { d.handleEvent(listenCtx, ev) }); err != nil {
		cancel()
		return fmt.Errorf("browser: listen target: %w", err)
	}
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		cancel()
		return errors.New("browser: driver closed")
	}
	d.listened = true
	d.listenCancel = cancel
	d.mu.Unlock()
	return nil
}

func (d *Driver) checkAttachNeeded() error {
	d.mu.Lock()
	closed := d.closed
	d.mu.Unlock()
	if closed {
		return errors.New("browser: driver closed")
	}
	return nil
}

// ensureTargetReady attaches d.ctx's target on d.ctx itself (never a temporary
// child context whose cancellation would tear down a caller-owned browser)
// using singleflight synchronization while respecting callerCtx cancellation.
func (d *Driver) ensureTargetReady(callerCtx context.Context) error {
	if callerCtx != nil && callerCtx.Err() != nil {
		return callerCtx.Err()
	}
	flight, err := d.startOrJoinAttach()
	if err != nil || flight == nil {
		return err
	}
	if callerCtx == nil || callerCtx.Done() == nil {
		<-flight.done
		return wrapAttachErr(flight.err)
	}
	select {
	case <-flight.done:
		return wrapAttachErr(flight.err)
	case <-callerCtx.Done():
		return callerCtx.Err()
	}
}

func (d *Driver) startOrJoinAttach() (*attachFlight, error) {
	d.attachMu.Lock()
	defer d.attachMu.Unlock()
	if err := d.checkAttachNeeded(); err != nil {
		return nil, err
	}
	if d.targetReady {
		return nil, nil
	}
	if d.attachInFlight != nil {
		return d.attachInFlight, nil
	}
	f := &attachFlight{done: make(chan struct{})}
	d.attachInFlight = f
	go func() {
		err := chromedp.Do(d.ctx)
		d.attachMu.Lock()
		f.err = err
		if err == nil {
			d.targetReady = true
		}
		if d.attachInFlight == f {
			d.attachInFlight = nil
		}
		d.attachMu.Unlock()
		close(f.done)
	}()
	return f, nil
}

func wrapAttachErr(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("browser: attach target: %w", err)
}

func (d *Driver) handleEvent(listenCtx context.Context, ev any) {
	switch e := ev.(type) {
	case *cdruntime.EventExceptionThrown:
		d.recordException(e)
	case *cdruntime.EventConsoleAPICalled:
		d.recordConsole(e)
	case *network.EventResponseReceived:
		d.recordHTTP(e)
	case *page.EventJavascriptDialogOpening:
		go d.acceptDialog(listenCtx)
	case *page.EventFrameNavigated:
		d.recordMainFrame(e)
	case *page.EventFrameStartedLoading:
		d.setMainFrameLoading(e.FrameID, true)
	case *page.EventFrameStoppedLoading:
		d.setMainFrameLoading(e.FrameID, false)
	case *page.EventFrameDetached:
		d.setMainFrameLoading(e.FrameID, false)
	}
}

func (d *Driver) acceptDialog(listenCtx context.Context) {
	if d.checkAttachNeeded() != nil || listenCtx.Err() != nil {
		return
	}
	ctx, cancel := context.WithTimeout(listenCtx, 2*time.Second)
	defer cancel()
	_ = chromedp.Do(ctx, chromedptest.Send(page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{
		Accept: true,
	}))
}

func (d *Driver) recordMainFrame(e *page.EventFrameNavigated) {
	if e.Frame == nil || e.Frame.ParentID != "" {
		return
	}
	d.mu.Lock()
	d.mainFrameID = e.Frame.ID
	d.mu.Unlock()
}

func (d *Driver) setMainFrameLoading(frameID cdp.FrameID, loading bool) {
	d.mu.Lock()
	if d.mainFrameID == "" || frameID == d.mainFrameID {
		d.mainFrameLoading = loading
	}
	d.mu.Unlock()
}

func (d *Driver) recordException(e *cdruntime.EventExceptionThrown) {
	msg := "uncaught exception"
	if e.ExceptionDetails != nil {
		msg = e.ExceptionDetails.Text
		if ex := e.ExceptionDetails.Exception; ex != nil {
			if ex.Description != "" {
				msg = ex.Description
			} else if len(ex.Value) > 0 {
				msg = string(ex.Value)
			}
		}
	}
	d.mu.Lock()
	if len(d.exceptions) < maxBufferedEvents {
		d.exceptions = append(d.exceptions, msg)
	}
	d.mu.Unlock()
}

func (d *Driver) recordConsole(e *cdruntime.EventConsoleAPICalled) {
	if e.Type != cdruntime.ConsoleAPICalledTypeError {
		return
	}
	parts := make([]string, 0, len(e.Args))
	for _, a := range e.Args {
		if a == nil {
			continue
		}
		if a.Description != "" {
			parts = append(parts, a.Description)
		} else if len(a.Value) > 0 {
			parts = append(parts, string(a.Value))
		}
	}
	d.mu.Lock()
	if len(d.consoleErr) < maxBufferedEvents {
		d.consoleErr = append(d.consoleErr, strings.Join(parts, " "))
	}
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
	if len(d.httpErrs) < maxBufferedEvents {
		d.httpErrs = append(d.httpErrs, HTTPError{URL: e.Response.URL, Status: int(e.Response.Status)})
	}
	d.mu.Unlock()
}

func (d *Driver) resetBuffers() {
	d.mu.Lock()
	d.exceptions = nil
	d.consoleErr = nil
	d.httpErrs = nil
	d.mainFrameLoading = false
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
		if c == nil {
			continue
		}
		p := cookieParamsFromHTTP(d.cfg.Origin, c)
		if err := chromedp.Do(ctx, chromedptest.Send(network.SetCookie, p)); err != nil {
			return fmt.Errorf("browser: set cookie %q: %w", c.Name, err)
		}
	}
	return nil
}

func cookieParamsFromHTTP(origin string, c *http.Cookie) network.SetCookieParams {
	secure, httpOnly := c.Secure, c.HttpOnly
	p := network.SetCookieParams{
		Name:     c.Name,
		Value:    c.Value,
		Path:     c.Path,
		Domain:   c.Domain,
		Secure:   &secure,
		HTTPOnly: &httpOnly,
	}
	if c.Domain == "" {
		p.URL = origin
	}
	switch c.SameSite {
	case http.SameSiteStrictMode:
		p.SameSite = network.CookieSameSiteStrict
	case http.SameSiteLaxMode:
		p.SameSite = network.CookieSameSiteLax
	case http.SameSiteNoneMode:
		p.SameSite = network.CookieSameSiteNone
	}
	if !c.Expires.IsZero() {
		p.Expires = timeToCDPEpoch(c.Expires)
	} else if c.MaxAge > 0 {
		const maxAgeSeconds = int64(math.MaxInt64 / time.Second)
		sec := int64(c.MaxAge)
		if sec > maxAgeSeconds {
			sec = maxAgeSeconds
		}
		p.Expires = timeToCDPEpoch(time.Now().Add(time.Duration(sec) * time.Second))
	}
	return p
}

func timeToCDPEpoch(t time.Time) cdp.TimeSinceEpoch {
	return cdp.TimeSinceEpoch(float64(t.Unix()) + float64(t.Nanosecond())/float64(time.Second))
}

func (d *Driver) performAction(ctx context.Context, a Action) (bool, error) {
	switch a.Kind {
	case ActionClick:
		return false, d.dispatchClick(ctx, a.X, a.Y)
	case ActionHover:
		return false, chromedp.Do(ctx, chromedptest.Send(input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type: input.DispatchMouseEventTypeMouseMoved, X: a.X, Y: a.Y,
		}))
	case ActionType:
		return false, chromedp.Do(ctx, chromedptest.Send(input.InsertText, input.InsertTextParams{Text: a.Text}))
	case ActionKey:
		return false, d.dispatchKey(ctx, a.Key)
	case ActionScroll:
		return false, d.dispatchScroll(ctx, a.X, a.Y, a.DeltaY)
	case ActionViewport:
		return false, d.setViewport(ctx, a.Width, a.Height)
	case ActionBack:
		return false, d.navigateHistory(ctx, -1)
	case ActionForward:
		return false, d.navigateHistory(ctx, 1)
	case ActionReload:
		return false, chromedp.Do(ctx, chromedp.Reload())
	case ActionWait:
		return false, chromedp.Do(ctx, chromedp.Sleep(50*time.Millisecond))
	case ActionSubmitForm:
		return d.dispatchSubmitForm(ctx, a.FormIndex, a.FormValues)
	default:
		return false, fmt.Errorf("browser: unknown action kind %q", a.Kind)
	}
}

func (d *Driver) dispatchSubmitForm(ctx context.Context, formIdx int, values map[string]string) (bool, error) {
	if values == nil {
		values = map[string]string{}
	}
	payload, err := json.Marshal(values)
	if err != nil {
		return false, err
	}
	js := fmt.Sprintf(`(() => {
		const forms = Array.from(document.querySelectorAll('form'));
		const form = forms[%d];
		if (!form) return false;
		const skipTypes = new Set(['hidden', 'submit', 'button', 'reset', 'file', 'image']);
		const formControls = Array.from(form.elements || []);
		const vals = %s || {};
		for (const [name, val] of Object.entries(vals)) {
			const active = formControls.filter(n => n &&
				['INPUT', 'TEXTAREA', 'SELECT'].includes(n.tagName) &&
				n.getAttribute && n.getAttribute('name') === name &&
				!n.matches(':disabled') &&
				!n.readOnly &&
				!skipTypes.has((n.type || '').toLowerCase()));
			if (active.length === 0) continue;
			const first = active[0];
			if (first.tagName === 'SELECT') {
				const opts = Array.from(first.options);
				const explicit = val !== '' ? opts.find(o => !o.matches(':disabled') && o.value === val) : null;
				const fallback = explicit || opts.find(o => !o.matches(':disabled') && o.value !== '');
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
		for (const el of formControls) {
			if (!el || !el.hasAttribute || !el.hasAttribute('data-hui-combobox-value') || el.value) continue;
			const picker = el.closest('[data-hui-combobox-pick]');
			if (!picker) continue;
			const opt = picker.querySelector('[role="option"][data-value]:not([data-value=""]):not([aria-disabled="true"])');
			if (!opt) continue;
			el.value = opt.getAttribute('data-value') || '';
			const textInput = picker.querySelector('[data-hui-combobox-input]');
			if (textInput) textInput.value = opt.getAttribute('data-label') || (opt.textContent || '').trim();
			el.dispatchEvent(new Event('input', { bubbles: true }));
			el.dispatchEvent(new Event('change', { bubbles: true }));
		}
		const submits = formControls.filter(el => (el.tagName === 'BUTTON' || el.tagName === 'INPUT') && (el.type || '').toLowerCase() === 'submit');
		const btn = submits.find(el => !el.matches(':disabled'));
		const reqSubmit = typeof HTMLFormElement !== 'undefined' && HTMLFormElement.prototype.requestSubmit;
		if (!btn && (submits.length > 0 || typeof reqSubmit !== 'function')) return false;
		let submitted = false;
		const onSubmit = () => { submitted = true; };
		EventTarget.prototype.addEventListener.call(form, 'submit', onSubmit, { capture: true, once: true });
		try {
			if (btn) btn.click();
			else reqSubmit.call(form);
		} finally {
			EventTarget.prototype.removeEventListener.call(form, 'submit', onSubmit, { capture: true });
		}
		return submitted;
	})()`, formIdx, string(payload))
	var dispatched bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(js, &dispatched)); err != nil {
		return false, err
	}
	return dispatched, nil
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
	domKey, domCode, text, vk := normalizeKey(key)
	down := input.DispatchKeyEventParams{
		Type:                  input.DispatchKeyEventTypeKeyDown,
		Key:                   domKey,
		Code:                  domCode,
		Text:                  text,
		UnmodifiedText:        text,
		WindowsVirtualKeyCode: vk,
	}
	up := input.DispatchKeyEventParams{
		Type:                  input.DispatchKeyEventTypeKeyUp,
		Key:                   domKey,
		Code:                  domCode,
		WindowsVirtualKeyCode: vk,
	}
	return chromedp.Do(ctx,
		chromedptest.Send(input.DispatchKeyEvent, down),
		chromedptest.Send(input.DispatchKeyEvent, up),
	)
}

func normalizeKey(key string) (domKey, domCode, text string, vk int64) {
	if key == " " || key == "Space" {
		return " ", "Space", " ", 32
	}
	return key, key, "", keyCodeFor(key)
}

func keyCodeFor(key string) int64 {
	switch key {
	case "Escape":
		return 27
	case "Tab":
		return 9
	case "Backspace":
		return 8
	case "ArrowLeft":
		return 37
	case "ArrowUp":
		return 38
	case "ArrowRight":
		return 39
	case "ArrowDown":
		return 40
	case "Delete":
		return 46
	case "Home":
		return 36
	case "End":
		return 35
	default:
		return 0
	}
}

func (d *Driver) setViewport(ctx context.Context, w, h int) error {
	d.mu.Lock()
	if w <= 0 {
		w = d.curWidth
	}
	if h <= 0 {
		h = d.curHeight
	}
	d.mu.Unlock()
	err := chromedp.Do(ctx, chromedptest.Send(emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
		Width: int64(w), Height: int64(h), DeviceScaleFactor: 1,
	}))
	if err == nil {
		d.mu.Lock()
		d.curWidth, d.curHeight = w, h
		d.mu.Unlock()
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
	if !d.isAllowedURL(hist.Entries[target].URL) {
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
	var raw []byte
	if err := chromedp.Do(ctx,
		chromedptest.EvalInto(js, &raw),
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
	); err != nil {
		return err
	}
	if len(raw) == 0 {
		return chromedp.ErrJSNull
	}
	return jsonexact.Unmarshal(raw, snap)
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
  const clickEls = doc.querySelectorAll('a[href], button:not([disabled]), input:not([disabled]):not([type="hidden"]):not([type="file"]), textarea:not([disabled]), select:not([disabled]), summary, [role="button"]:not([aria-disabled="true"]), [role="link"], [data-cui-open], [data-cui-action]');
  for (const el of clickEls) {
    if (clickTargets.length >= 60) break;
    if (el.matches(':disabled')) continue;
    const tag = (el.tagName || '').toLowerCase();
    const elType = (el.type || '').toLowerCase();
    let href = '';
    let isFormSubmit = false;
    if (tag === 'a') {
      const target = (el.getAttribute('target') || '').toLowerCase();
      if (target === '_blank' || el.hasAttribute('download')) continue;
      const rawHref = (el.getAttribute('href') || '').trim();
      const lowerHref = rawHref.toLowerCase();
      if (!rawHref || lowerHref.startsWith('mailto:') || lowerHref.startsWith('tel:') || lowerHref.startsWith('javascript:')) continue;
      const resolvedHref = typeof el.href === 'string' ? el.href : (el.href && el.href.baseVal) || '';
      if (resolvedHref) {
        try { href = new URL(resolvedHref, doc.baseURI || win.location.href).href; } catch (_) { continue; }
      }
    } else if (el.form && ((tag === 'button' && elType === 'submit') || (tag === 'input' && (elType === 'submit' || elType === 'image')))) {
      const effTarget = (el.getAttribute('formtarget') || el.form.getAttribute('target') || '').toLowerCase();
      if (effTarget === '_blank') continue;
      const rawAction = (el.getAttribute('formaction') || el.form.getAttribute('action') || '').trim();
      if (rawAction.toLowerCase().includes('/logout')) continue;
      const hasEmptyRequiredPicker = Array.from(el.form.elements || []).some(ctrl => {
        if (!ctrl || !ctrl.hasAttribute || !ctrl.hasAttribute('data-hui-combobox-value') || ctrl.value) return false;
        const picker = ctrl.closest('[data-hui-combobox-pick]');
        if (!picker) return false;
        const inp = picker.querySelector('[data-hui-combobox-input]');
        return !!(inp && (inp.getAttribute('aria-required') === 'true' || inp.required));
      });
      if (hasEmptyRequiredPicker) continue;
      if (rawAction) {
        try { href = new URL(rawAction, doc.baseURI || win.location.href).href; } catch (_) { continue; }
      }
      isFormSubmit = !el.form.hasAttribute('data-cui-rpc') && !el.form.hasAttribute('data-cui-spa');
    }
    const pt = hitVisible(el);
    if (!pt) continue;
    const inputBtnVal = (tag === 'input' && (elType === 'submit' || elType === 'button')) ? (el.value || '') : '';
    const label = ((el.getAttribute('aria-label') || el.textContent || inputBtnVal || el.getAttribute('name') || el.getAttribute('placeholder') || '').replace(/\s+/g, ' ').trim()).slice(0, 64);
    clickTargets.push({
      tag,
      label,
      href,
      is_form_submit: isFormSubmit,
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
  const reWidthRight = /(?:(?:min|max)-width\s*:\s*|width\s*(?:<=|>=|<|>)\s*)(\d+(?:\.\d+)?)(px|rem|em)/gi;
  const reWidthLeft = /(\d+(?:\.\d+)?)(px|rem|em)\s*(?:<=|>=|<|>)\s*(?=width\b)/gi;
  function addWidth(val, unit) {
    const num = parseFloat(val);
    if (!Number.isFinite(num)) return;
    const px = Math.round(unit.toLowerCase() === 'px' ? num : num * 16);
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
  const skipFieldTypes = new Set(['hidden', 'submit', 'button', 'reset', 'file', 'image']);
  const allForms = Array.from(doc.querySelectorAll('form'));
  for (let i = 0; i < allForms.length && formTargets.length < 10; i++) {
    const form = allForms[i];
    const r = form.getBoundingClientRect();
    if (r.width < 2 || r.height < 2) continue;
    const formControls = Array.from(form.elements || []);
    const hasVisibleControl = formControls.some(el => {
      if (!el || typeof el.getBoundingClientRect !== 'function') return false;
      const cr = el.getBoundingClientRect();
      return cr.width > 0 && cr.height > 0 && win.getComputedStyle(el).visibility === 'visible';
    });
    if (!hasVisibleControl) continue;
    const submitBtn = formControls.find(el => (el.tagName === 'BUTTON' || el.tagName === 'INPUT') && (el.type || '').toLowerCase() === 'submit' && !el.matches(':disabled'));
    if (!submitBtn) continue;
    const effTarget = (submitBtn.getAttribute('formtarget') || form.getAttribute('target') || '').toLowerCase();
    if (effTarget === '_blank') continue;
    const rawAction = (submitBtn.getAttribute('formaction') || form.getAttribute('action') || '').trim();
    if (rawAction.toLowerCase().includes('/logout')) continue;
    let action = rawAction;
    if (rawAction) {
      try { action = new URL(rawAction, doc.baseURI || win.location.href).href; } catch (_) { continue; }
    }
    const fields = [];
    const seen = new Set();
    for (const el of formControls) {
      if (!['INPUT', 'TEXTAREA', 'SELECT'].includes(el.tagName)) continue;
      const name = (el.getAttribute && el.getAttribute('name')) || '';
      if (!name || name === '_csrf' || seen.has(name) || el.matches(':disabled') || el.readOnly) continue;
      const t = (el.type || el.tagName || '').toLowerCase();
      if (skipFieldTypes.has(t)) continue;
      seen.add(name);
      fields.push({ name, type: t, required: !!el.required });
    }
    const hasPicker = formControls.some(el => el && el.hasAttribute && el.hasAttribute('data-hui-combobox-value'));
    if (fields.length === 0 && !hasPicker) continue;
    const label = ((submitBtn.getAttribute('aria-label') || submitBtn.textContent || submitBtn.value || rawAction || 'form').replace(/\s+/g, ' ').trim()).slice(0, 64);
    const isSpaForm = form.hasAttribute('data-cui-rpc') || form.hasAttribute('data-cui-spa');
    formTargets.push({ index: i, action, method: (form.getAttribute('method') || 'get').toLowerCase(), label, is_spa_form: isSpaForm, fields });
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
