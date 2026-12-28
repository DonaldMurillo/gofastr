package devbrowser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"

	"github.com/DonaldMurillo/gofastr/core/textsafe"
	"github.com/DonaldMurillo/gofastr/framework/testkit/axetest"
	"github.com/DonaldMurillo/gofastr/internal/jsonexact"
)

const (
	stepBudget   = 5 * time.Second
	settleBudget = 12 * time.Second
	swapBudget   = 5 * time.Second
	targetPoll   = 50 * time.Millisecond
	htmlBytes    = 64 << 10
	valueBytes   = 64 << 10
	shotHeight   = 6000
)

type Report struct {
	URL    string `json:"url"`
	Title  string `json:"title"`
	Status int64  `json:"status,omitempty"`
	// Console holds the lines since the last report, FailedRequests every failure since the page was opened.
	Console        []string  `json:"console,omitempty"`
	FailedRequests []Request `json:"failed_requests,omitempty"`
	// Overflow is by how many pixels the page is wider than its window.
	Overflow int    `json:"overflows_right_by,omitempty"`
	Note     string `json:"note,omitempty"`
	Outline  string `json:"-"`
}

func caughtUp(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, swapBudget)
	defer cancel()
	for {
		behind, err := chromedp.Run(ctx, chromedp.Evaluate[bool](`!!window.__gofastrLiveReload?.waiting`))
		if err == nil && !behind {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(quietPoll):
		}
	}
}

func (b *Browser) read(ctx context.Context, fn func(tab context.Context) error) error {
	return b.use(ctx, callBudget, func(tab context.Context) error {
		caughtUp(tab)
		return fn(tab)
	})
}

// settle waits for the page to load, hydrate and stop asking for more. A page that never does is reported with why.
func (b *Browser) settle(tab context.Context) (note string) {
	ctx, cancel := context.WithTimeout(tab, settleBudget)
	defer cancel()
	current := caughtUp(ctx)
	err := chromedp.Do(ctx, axetest.WaitReady())
	quiet := b.log.waitQuiet(ctx)
	switch {
	case tab.Err() != nil:
		return ""
	case !current:
		return "the page still shows the last build: it waits for the next one, see dev_status"
	case err != nil:
		return "the page did not settle: " + err.Error()
	case !quiet:
		return "the page did not settle: it still waits for requests or keeps making them"
	}
	return ""
}

func (b *Browser) report(tab context.Context) (Report, error) {
	out := Report{Note: b.settle(tab)}
	facts, err := chromedp.Run(tab, chromedp.Evaluate[struct {
		URL, Title string
		Overflow   int
	}](`({URL: location.href, Title: document.title, Overflow: Math.max(0, document.documentElement.scrollWidth - document.documentElement.clientWidth)})`))
	if err != nil {
		return out, err
	}
	out.URL, out.Title, out.Overflow = facts.URL, facts.Title, facts.Overflow
	if out.Outline, err = outline(tab, origin(out.URL)); err != nil {
		return out, err
	}
	b.log.waitPrinted(tab)
	out.Console, out.FailedRequests = b.log.unreported()
	return out, nil
}

type Step struct{ Do, Target, Value string }

// Act runs steps in order, stops at the first that fails, and reports the page they lead to.
func (b *Browser) Act(ctx context.Context, steps []Step) (Report, error) {
	var out Report
	err := b.use(ctx, callBudget, func(tab context.Context) error {
		if len(steps) > 0 {
			caughtUp(tab)
		}
		for i, s := range steps {
			if err := s.run(tab); err != nil {
				return fmt.Errorf("step %d (%s %s): %w", i+1, s.Do, s.Target, err)
			}
			// A click may start a navigation or an island swap the next step depends on.
			if i < len(steps)-1 {
				b.settle(tab)
			}
		}
		var err error
		out, err = b.report(tab)
		return err
	})
	return out, err
}

var stepKeys = map[string]string{
	"enter": kb.Enter, "tab": kb.Tab, "escape": kb.Escape, "backspace": kb.Backspace, "delete": kb.Delete, "space": " ",
	"arrowdown": kb.ArrowDown, "arrowup": kb.ArrowUp, "arrowleft": kb.ArrowLeft, "arrowright": kb.ArrowRight,
	"home": kb.Home, "end": kb.End, "pagedown": kb.PageDown, "pageup": kb.PageUp,
}

func (s Step) run(tab context.Context) error {
	ctx, cancel := context.WithTimeout(tab, stepBudget)
	defer cancel()
	switch s.Do {
	case "press":
		return s.press(ctx)
	case "back":
		return chromedp.Do(ctx, chromedp.NavigateBack())
	case "reload":
		return chromedp.Do(ctx, chromedp.Reload())
	case "wait_text":
		return waitTrue(ctx, fmt.Sprintf("document.body?.innerText.includes(%s)", quoteJS(s.Value)), "the page never showed that text")
	}
	el, err := find(ctx, s.Target)
	if err != nil {
		return err
	}
	action, err := s.on(el)
	if err != nil {
		return err
	}
	if err := chromedp.Do(ctx, action); err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return errors.New("the element is there but could not be used in 5 seconds: it may be hidden, disabled or covered")
		}
		return err
	}
	return nil
}

func (s Step) press(ctx context.Context) error {
	key, ok := stepKeys[strings.ToLower(s.Value)]
	if !ok {
		if len([]rune(s.Value)) != 1 {
			return fmt.Errorf("unknown key %q", s.Value)
		}
		key = s.Value
	}
	if s.Target == "" {
		return chromedp.Do(ctx, chromedp.KeyEvent(key))
	}
	el, err := find(ctx, s.Target)
	if err != nil {
		return err
	}
	return chromedp.Do(ctx, chromedp.SendKeys(el, key))
}

func (s Step) on(el chromedp.NodeIDs) (chromedp.Action[chromedp.Void], error) {
	switch s.Do {
	case "click":
		return chromedp.Click(el), nil
	case "fill":
		return chromedp.Steps(chromedp.Clear(el), chromedp.SendKeys(el, s.Value)), nil
	case "select":
		return selectOption(el, s.Value), nil
	case "hover":
		return hover(el), nil
	case "scroll_to":
		return chromedp.ScrollIntoView(el), nil
	}
	return nil, fmt.Errorf("unknown step %q", s.Do)
}

func hover(el chromedp.NodeIDs) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, t *chromedp.Target) error {
		if err := chromedp.Do(ctx, chromedp.ScrollIntoView(el)); err != nil {
			return err
		}
		box, err := chromedp.Run(ctx, chromedp.Dimensions(el))
		if err != nil {
			return err
		}
		if len(box.Content) < 8 {
			return errors.New("the element has no box to point at")
		}
		_, err = chromedp.MouseEvent("mouseMoved", (box.Content[0]+box.Content[4])/2, (box.Content[1]+box.Content[5])/2)(ctx, t)
		return err
	})
}

const selectJS = `function(want) {
	const o = [...(this.options || [])].find(o => o.value === want || o.label.trim() === want);
	if (!o) return false;
	this.value = o.value;
	this.dispatchEvent(new Event('input', {bubbles: true}));
	this.dispatchEvent(new Event('change', {bubbles: true}));
	return true;
}`

func selectOption(el chromedp.NodeIDs, want string) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
		ok, err := callOn[bool](ctx, el, selectJS, want)
		if err == nil && !ok {
			err = fmt.Errorf("it has no option %q", want)
		}
		return err
	})
}

func callOn[T any](ctx context.Context, el chromedp.NodeIDs, fn string, args ...any) (T, error) {
	var zero T
	obj, err := chromedp.Call(ctx, dom.ResolveNode, dom.ResolveNodeParams{NodeID: el[0]})
	if err != nil {
		return zero, err
	}
	defer func() {
		done, cancel := context.WithTimeout(context.WithoutCancel(ctx), stepBudget)
		defer cancel()
		_, _ = chromedp.Call(done, runtime.ReleaseObject, runtime.ReleaseObjectParams{ObjectID: obj.Object.ObjectID})
	}()
	return chromedp.Run(ctx, chromedp.CallFunctionOn[T](fn, func(p *runtime.CallFunctionOnParams) { p.ObjectID = obj.Object.ObjectID }, args...))
}

func quoteJS(s string) string {
	data, err := json.Marshal(s)
	if err != nil {
		return `""`
	}
	return string(data)
}

func waitTrue(ctx context.Context, js, otherwise string) error {
	for {
		ok, err := chromedp.Run(ctx, chromedp.Evaluate[bool]("!!("+js+")"))
		if ok {
			return nil
		}
		if err != nil && ctx.Err() == nil && !errors.Is(err, chromedp.ErrJSNull) {
			return err
		}
		select {
		case <-ctx.Done():
			return errors.New(otherwise)
		case <-time.After(targetPoll):
		}
	}
}

// find resolves target: a reference from the outline ("e12"), "text=" and the words an element shows, or a CSS selector.
func find(ctx context.Context, target string) (chromedp.NodeIDs, error) {
	if target == "" {
		return nil, errors.New("target is empty: give a reference from the outline, text=…, or a CSS selector")
	}
	if n, ok := strings.CutPrefix(target, "e"); ok {
		if id, err := strconv.ParseInt(n, 10, 64); err == nil {
			return findRef(ctx, cdp.BackendNodeID(id))
		}
	}
	js := "document.querySelector(" + quoteJS(target) + ")"
	if words, ok := strings.CutPrefix(target, "text="); ok {
		js = "(" + byTextJS + ")(" + quoteJS(words) + ")"
	}
	if err := waitTrue(ctx, js, "nothing on the page matches it"); err != nil {
		return nil, err
	}
	nodes, err := chromedp.Run(ctx, chromedp.QueryNodeIDs(chromedp.JSPath(js)))
	if err != nil {
		return nil, err
	}
	return nodes[:1], nil
}

// byTextJS prefers what can be used to what only shows the words, and the innermost of those.
const byTextJS = `words => {
	const want = words.trim().toLowerCase();
	const seen = e => e.getClientRects().length > 0;
	const says = e => [e.innerText, e.getAttribute('aria-label'), e.type === 'password' ? '' : e.value, e.placeholder]
		.filter(s => typeof s === 'string').map(s => s.trim().toLowerCase());
	const usable = [...document.querySelectorAll('a,button,input,select,textarea,summary,label,[role],[tabindex]')].filter(seen);
	const inner = list => list.filter(e => !list.some(o => o !== e && e.contains(o)))[0];
	return usable.find(e => says(e).includes(want)) || inner(usable.filter(e => says(e).some(s => s.includes(want)))) ||
		inner([...document.querySelectorAll('body *')].filter(e => seen(e) && says(e).some(s => s.includes(want)))) || null;
}`

func findRef(ctx context.Context, id cdp.BackendNodeID) (chromedp.NodeIDs, error) {
	res, err := chromedp.Call(ctx, dom.PushNodesByBackendIDsToFrontend, dom.PushNodesByBackendIDsToFrontendParams{BackendNodeIDs: []cdp.BackendNodeID{id}})
	if err != nil || len(res.NodeIDs) == 0 || res.NodeIDs[0] == 0 {
		return nil, errors.New("that reference is gone, the page has changed: read it again with browser_page")
	}
	return chromedp.NodeIDs(res.NodeIDs), nil
}

// HTML returns the markup of target, or of the whole page, cut to 64 KiB.
func (b *Browser) HTML(ctx context.Context, target string) (html string, cut bool, err error) {
	err = b.read(ctx, func(tab context.Context) error {
		if target == "" {
			target = "html"
		}
		step, cancel := context.WithTimeout(tab, stepBudget)
		defer cancel()
		el, err := find(step, target)
		if err != nil {
			return err
		}
		html, err = callOn[string](step, el, "function() { return this.outerHTML }")
		return err
	})
	if len(html) > htmlBytes {
		return textsafe.Truncate(html, htmlBytes), true, err
	}
	return html, false, err
}

func (b *Browser) Read(ctx context.Context) (Report, error) { return b.Act(ctx, nil) }

// Traffic returns every console line and request since the page was opened.
func (b *Browser) Traffic(ctx context.Context) (console []string, requests []Request, err error) {
	err = b.read(ctx, func(tab context.Context) error {
		b.log.waitPrinted(tab)
		console, requests = b.log.all()
		return nil
	})
	return console, requests, err
}

// Screenshot is a PNG of the window, of target, or of the whole page down to 6000 pixels.
func (b *Browser) Screenshot(ctx context.Context, target string, fullPage bool) (png []byte, err error) {
	err = b.use(ctx, callBudget, func(tab context.Context) error {
		b.settle(tab)
		if target != "" {
			step, cancel := context.WithTimeout(tab, stepBudget)
			defer cancel()
			el, err := find(step, target)
			if err != nil {
				return err
			}
			png, err = chromedp.Run(step, chromedp.Screenshot(el))
			return err
		}
		params := page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatPng, FromSurface: new(true)}
		if fullPage {
			size, err := chromedp.Run(tab, chromedp.Evaluate[[]float64](`[document.documentElement.clientWidth, document.documentElement.scrollHeight]`))
			if err != nil {
				return err
			}
			params.CaptureBeyondViewport = new(true)
			params.Clip = &page.Viewport{Width: size[0], Height: min(size[1], shotHeight), Scale: 1}
		}
		shot, err := chromedp.Call(tab, page.CaptureScreenshot, params)
		png = shot.Data
		return err
	})
	return png, err
}

// Eval runs js in the page, waits for a promise it returns, and returns its value, or an error for one over 64 KiB.
func (b *Browser) Eval(ctx context.Context, js string) (value any, err error) {
	err = b.read(ctx, func(tab context.Context) error {
		res, err := chromedp.Call(tab, runtime.Evaluate, runtime.EvaluateParams{
			Expression: js, ReturnByValue: new(true), AwaitPromise: new(true), ReplMode: new(true), UserGesture: new(true),
		})
		if err != nil {
			return err
		}
		if res.ExceptionDetails != nil {
			thrown := &chromedp.ExceptionError{ExceptionDetails: res.ExceptionDetails}
			return errors.New(textsafe.Truncate(thrown.Error(), keptLine))
		}
		if n := len(res.Result.Value); n > valueBytes {
			return fmt.Errorf("the script ran, but its value is %d bytes of JSON and at most %d are returned: return less of it", n, valueBytes)
		}
		if len(res.Result.Value) == 0 {
			value = string(res.Result.Type)
			return nil
		}
		return jsonexact.Unmarshal(res.Result.Value, &value)
	})
	return value, err
}

func setScheme(mode string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void]("window.__gofastr_colorScheme && " + quoteJS(mode) + " && void window.__gofastr_colorScheme.set(" + quoteJS(mode) + ")")
}

func (b *Browser) Audit(ctx context.Context) (found []axetest.Violation, err error) {
	err = b.use(ctx, callBudget, func(tab context.Context) error {
		b.settle(tab)
		// The scan stops the page's animations and stores each scheme as the visitor's choice; both are undone after it.
		chosen, err := chromedp.Run(tab, chromedp.Evaluate[string](`window.__gofastr_colorScheme ? window.__gofastr_colorScheme.get() : ''`))
		if err != nil {
			return err
		}
		found, err = axetest.ScanSchemes(tab, axetest.Schemes, nil)
		undo, cancel := context.WithTimeout(b.tab, stepBudget)
		defer cancel()
		return errors.Join(err, chromedp.Do(undo, setScheme(chosen), chromedp.Reload()))
	})
	return found, err
}
