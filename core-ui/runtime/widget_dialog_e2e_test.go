package runtime

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// dialogChrome is the markup core-ui/widget's defaultSkeleton emits for a
// centered modal (TestModalChromeIsADialog pins the server side).
func dialogChrome(name, attrs string) string {
	return `<dialog class="cui-widget cui-pos-center" data-cui-widget="` + name + `" aria-label="` + name + `" open` + attrs + `>` +
		`<div class="cui-panel"><div class="cui-slot cui-slot-body"><button id="` + name + `-a">a</button><button id="` + name + `-b">b</button></div></div></dialog>`
}

// dialogServer serves the runtime, a page with a trigger and an outside
// button, and chrome from the map. widgetfocus.js is held until free.
func dialogServer(t *testing.T, widgets string, chrome map[string]string) (url string, free func()) {
	t.Helper()
	js, err := RuntimeJS()
	if err != nil {
		t.Fatal(err)
	}
	mod, ok := Module("widgetfocus")
	if !ok {
		t.Fatal("widgetfocus module not embedded")
	}
	release := make(chan struct{})
	var once sync.Once
	free = func() { once.Do(func() { close(release) }) }
	mux := http.NewServeMux()
	handleRuntimeModules(t, mux)
	mux.HandleFunc("/__gofastr/runtime/widgetfocus.js", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, mod)
	})
	mux.HandleFunc("/__gofastr/runtime.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		fmt.Fprint(w, js)
	})
	mux.HandleFunc("/__gofastr/widgets", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, widgets)
	})
	mux.HandleFunc("/chrome/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, chrome[strings.TrimPrefix(r.URL.Path, "/chrome/")])
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		fmt.Fprint(w, `<!doctype html><html><head><title>dlg</title></head><body><main>
<button id="trigger">open</button><button id="outside">outside</button></main>
<span id="ready">ready</span><script src="/__gofastr/runtime.js"></script></body></html>`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Cleanup(free)
	return srv.URL, free
}

func dialogCfg(name string, escape, click bool) string {
	return fmt.Sprintf(`{"hidden":true,"cfg":{"name":%q,"chromePath":"/chrome/%s","backdrop":true,"closeOnEscape":%t,"closeOnClick":%t}}`, name, name, escape, click)
}

func openDialog(name string) chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Focus(chromedp.ID(`trigger`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('`+name+`')`, chromedp.EvalAsValue),
		chromedp.Poll[chromedp.Void](`document.activeElement?.id === '`+name+`-a'`, chromedp.WithPollingTimeout(10*time.Second)),
	)
}

// A default-chrome modal opens as a modal <dialog>: in the top layer, no
// backdrop div, and the page scroll locked.
func TestModalWidgetOpensAsNativeDialog(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{"dlg": dialogChrome("dlg", "")})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var got struct {
		Modal, Backdrop, Locked bool
	}
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		openDialog("dlg"),
		chromedptest.EvalInto(`({
			Modal: document.querySelector('[data-cui-widget="dlg"]').matches(':modal'),
			Backdrop: !!document.querySelector('[data-cui-backdrop]'),
			Locked: document.documentElement.style.overflow === 'hidden',
		})`, &got),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !got.Modal {
		t.Error("the modal widget's <dialog> is not :modal; showModal() was not called")
	}
	if got.Backdrop {
		t.Error("a backdrop div was created for a <dialog> root; ::backdrop paints the scrim")
	}
	if !got.Locked {
		t.Error("page scroll is not locked while the dialog is open")
	}
}

// #753: Tab pressed before widgetfocus loads never moves focus out of the
// modal, because the browser makes the page inert from the moment it opens.
func TestTabBeforeFocusModuleStaysInDialog(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{"dlg": dialogChrome("dlg", "")})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var escaped []string
	var tabs []chromedp.Action[chromedp.Void]
	for range 5 {
		tabs = append(tabs, chromedp.KeyEvent(kb.Tab), chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			var id string
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => { const a = document.activeElement; return a && a.closest('main') ? a.id : ''; })()`, &id)); err != nil {
				return err
			}
			if id != "" {
				escaped = append(escaped, id)
			}
			return nil
		}))
	}
	var loaded bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		openDialog("dlg"),
		chromedp.Steps(tabs...),
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules.widgetfocus`, &loaded),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if loaded {
		t.Fatal("setup: widgetfocus loaded; the held response did not hold")
	}
	if len(escaped) > 0 {
		t.Fatalf("Tab moved focus out of the open modal to %v", escaped)
	}
}

// Escape, with widgetfocus never loaded, closes the dialog and hands focus
// back to the trigger; a modal that refuses Escape stays open.
func TestDialogEscapeClosesWithoutFocusModule(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+","+dialogCfg("stay", false, false)+"]", map[string]string{
		"dlg":  dialogChrome("dlg", ""),
		"stay": dialogChrome("stay", ` closedby="none"`),
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var closed, back, stayOpen, unlocked bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		openDialog("dlg"),
		chromedp.KeyEvent(kb.Escape),
		chromedptest.PollInto(`!document.querySelector('[data-cui-widget="dlg"]')`, &closed, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.activeElement?.id === 'trigger'`, &back),
		chromedptest.EvalInto(`document.documentElement.style.overflow === ''`, &unlocked),
		openDialog("stay"),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="stay"]')?.matches(':modal')`, &stayOpen),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !closed {
		t.Fatal("Escape did not close the <dialog> modal")
	}
	if !back {
		t.Error("focus did not return to the trigger after Escape")
	}
	if !unlocked {
		t.Error("page scroll stayed locked after the dialog closed")
	}
	if !stayOpen {
		t.Error("Escape closed a modal declared closeOnEscape=false")
	}
}

// A click on the scrim closes the dialog; a press that starts in the panel
// and ends on the scrim (a dragged text selection) does not.
func TestDialogBackdropClickCloses(t *testing.T) {
	chromedptest.Parallel(t)
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{"dlg": dialogChrome("dlg", "")})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var afterDrag, afterClick bool
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(800, 600),
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		openDialog("dlg"),
		chromedp.Func(func(ctx context.Context, _ *chromedp.Target) error {
			var r struct{ X, Y float64 }
			if err := chromedp.Do(ctx, chromedptest.EvalInto(`(() => { const b = document.getElementById('dlg-a').getBoundingClientRect(); return {X: b.x + 2, Y: b.y + 2}; })()`, &r)); err != nil {
				return err
			}
			return chromedp.Do(ctx,
				chromedp.MouseEvent("mousePressed", r.X, r.Y, chromedp.ButtonLeft, chromedp.ClickCount(1)),
				chromedp.MouseEvent("mouseMoved", 5, 5, chromedp.ButtonLeft),
				chromedp.MouseEvent("mouseReleased", 5, 5, chromedp.ButtonLeft, chromedp.ClickCount(1)),
			)
		}),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]')`, &afterDrag),
		chromedp.MouseClickXY(5, 5),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]')`, &afterClick),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !afterDrag {
		t.Error("a press started in the panel and released on the scrim closed the dialog")
	}
	if afterClick {
		t.Error("a click on the scrim did not close the dialog")
	}
}

// A panel opened over a <dialog> modal mounts inside it, so it is not inert
// under the top layer, and goes back to <body> when the modal closes.
func TestPanelOverDialogMountsInside(t *testing.T) {
	chromedptest.Parallel(t)
	panel := `{"hidden":true,"cfg":{"name":"pop","chromePath":"/chrome/pop","closeOnEscape":true}}`
	url, free := dialogServer(t, "["+dialogCfg("dlg", true, true)+","+panel+"]", map[string]string{
		"dlg": dialogChrome("dlg", ""),
		"pop": `<div class="cui-widget cui-pos-top-right" data-cui-widget="pop"><button id="pop-btn">pop</button></div>`,
	})
	free()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var inside, clickable, popEsc, dlgOpen, outBody bool
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		openDialog("dlg"),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('pop')`, chromedp.EvalAsValue),
		chromedp.WaitVisible(chromedp.ID(`pop-btn`)),
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="dlg"]').contains(document.getElementById('pop-btn'))`, &inside),
		chromedptest.EvalInto(`(() => { const b = document.getElementById('pop-btn').getBoundingClientRect(); return document.elementFromPoint(b.x + b.width / 2, b.y + b.height / 2)?.id === 'pop-btn'; })()`, &clickable),
		// Escape closes the panel above the modal, and only the panel.
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)),
		chromedp.Focus(chromedp.ID(`pop-btn`)),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(`!document.querySelector('[data-cui-widget="pop"]')`, &popEsc),
		chromedptest.EvalInto(`!!document.querySelector('[data-cui-widget="dlg"]')?.matches(':modal')`, &dlgOpen),
		// Reopen the panel, close the modal under it: the panel lands in <body>.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('pop')`, chromedp.EvalAsValue),
		chromedp.WaitVisible(chromedp.ID(`pop-btn`)),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('dlg')`),
		chromedptest.EvalInto(`document.querySelector('[data-cui-widget="pop"]')?.parentElement === document.body`, &outBody),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !inside {
		t.Error("the panel opened over the dialog was not mounted inside it")
	}
	if !clickable {
		t.Error("the panel opened over the dialog does not take the pointer")
	}
	if !popEsc {
		t.Error("Escape did not close the panel above the modal")
	}
	if !dlgOpen {
		t.Error("the Escape that closed the panel above the modal also closed the modal")
	}
	if !outBody {
		t.Error("the panel did not move back to <body> when the dialog under it closed")
	}
}

// A modal opened from inside a modal stacks: the inner one is on top and
// owns Tab, Escape and the scrim click, each of which closes it alone and
// hands focus back to its trigger in the outer modal; the scroll lock
// holds until the last modal closes.
func TestStackedDialogsCloseOneAtATime(t *testing.T) {
	chromedptest.Parallel(t)
	outer := `<dialog class="cui-widget cui-pos-center" data-cui-widget="a" aria-label="a" open><div class="cui-panel"><div class="cui-slot cui-slot-body">` +
		`<button id="a-a">a</button><button id="a-b" data-cui-open="b">open b</button></div></div></dialog>`
	url, free := dialogServer(t, "["+dialogCfg("a", true, true)+","+dialogCfg("b", true, true)+"]", map[string]string{"a": outer, "b": dialogChrome("b", "")})
	free()
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	type state struct {
		A, B, BOnTop, Locked bool
		Active               string
	}
	const read = `(() => { const A = document.querySelector('[data-cui-widget="a"]'), B = document.querySelector('[data-cui-widget="b"]');
		const r = B && B.querySelector('#b-a').getBoundingClientRect();
		return { A: !!A?.matches(':modal'), B: !!B?.matches(':modal'),
			BOnTop: !!r && !!document.elementFromPoint(r.x + 2, r.y + 2)?.closest('[data-cui-widget="b"]'),
			Locked: document.documentElement.style.overflow === 'hidden',
			Active: document.activeElement?.id || '' }; })()`
	openB := chromedp.Steps(
		chromedp.Click(chromedp.ID(`a-b`)),
		chromedp.Poll[chromedp.Void](`document.activeElement?.id === 'b-a'`, chromedp.WithPollingTimeout(10*time.Second)),
	)
	var open, tabbed, esc, scrim, last state
	if err := chromedp.Do(ctx,
		chromedp.EmulateViewport(800, 600),
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		openDialog("a"),
		chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules.widgetfocus`, chromedp.WithPollingTimeout(10*time.Second)),
		openB,
		chromedptest.EvalInto(read, &open),
		chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(kb.Tab), chromedp.KeyEvent(kb.Tab),
		chromedptest.EvalInto(read, &tabbed),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(read, &esc),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !open.A || !open.B || !open.BOnTop || !open.Locked {
		t.Fatalf("with b opened from a, want both modal, b on top, page locked; got %+v", open)
	}
	if tabbed.Active != "b-b" {
		t.Errorf("Tab left the inner modal: focus on %q after three Tabs from b-a, want b-b", tabbed.Active)
	}
	if !esc.A || esc.B || esc.Active != "a-b" || !esc.Locked {
		t.Fatalf("Escape must close only b and return focus to its trigger in a; got %+v", esc)
	}
	if err := chromedp.Do(ctx,
		openB,
		chromedp.MouseClickXY(5, 5),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(read, &scrim),
		chromedp.KeyEvent(kb.Escape),
		chromedp.Sleep(300*time.Millisecond),
		chromedptest.EvalInto(read, &last),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if !scrim.A || scrim.B || scrim.Active != "a-b" || !scrim.Locked {
		t.Errorf("a click on b's scrim must close only b and keep focus in a; got %+v", scrim)
	}
	if last.A || last.Locked || last.Active != "trigger" {
		t.Errorf("Escape on a alone must close it, release the lock and return focus to the page trigger; got %+v", last)
	}
}

// Clicking a modal's backdrop, tapping its close button, or closing it on a
// navigation/drag dismiss must not leave focus on a tabindex="-1" page
// landmark (e.g. .layout-content or <article tabindex="-1"> focused by iOS
// Safari when tapping an enclosed button), which would paint a blue ring
// around the entire page.
func TestDialogBackdropClickDoesNotFocusLandmark(t *testing.T) {
	chromedptest.Parallel(t)
	chrome := `<dialog class="cui-widget cui-pos-center" data-cui-widget="dlg" aria-label="dlg" open>` +
		`<div class="cui-panel"><div class="cui-slot cui-slot-body">` +
		`<button id="dlg-close" type="button" data-cui-action="close">Close</button>` +
		`</div></div></dialog>`
	url, _ := dialogServer(t, "["+dialogCfg("dlg", true, true)+"]", map[string]string{
		"dlg": chrome,
	})
	ctx := chromedptest.Context(t, chromedptest.Timeout(60*time.Second), chromedptest.Reusable())
	var activeAfterBackdrop, activeAfterCloseClick, activeAfterCloseKey, activeAfterDetachedNav string
	if err := chromedp.Do(ctx,
		chromedp.Navigate(url+"/"),
		chromedp.WaitVisible(chromedp.ID(`ready`)),
		chromedp.Evaluate[chromedp.Void](`(() => { const m = document.querySelector('main'); m.tabIndex = -1; m.id = 'page-landmark'; m.focus(); })()`),
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') })`),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.matches(':modal')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.MouseClickXY(5, 5),
		chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterBackdrop),
		// Clicking [data-cui-action="close"] returns focus to the opening button trigger
		// rather than falling back to the tabindex=-1 landmark.
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('page-landmark').focus(); window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') }); })()`),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('#dlg-close')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Click(chromedp.ID(`dlg-close`)),
		chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterCloseClick),
		// Keyboard activation of [data-cui-action="close"] also returns focus to the trigger.
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') })`),
		chromedp.Poll[chromedp.Void](`document.activeElement?.id === 'dlg-close'`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.PressEnter(),
		chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterCloseKey),
		// Navigation / detached trigger close (closeWidget(name, true) or detached pf) must blur the landmark.
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('page-landmark').focus(); window.__gofastr.openWidget('dlg', { btn: document.getElementById('trigger') }); })()`),
		chromedp.Poll[chromedp.Void](`!!document.querySelector('[data-cui-widget="dlg"]')?.matches(':modal')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(() => { document.getElementById('trigger').remove(); window.__gofastr.closeWidget('dlg'); })()`),
		chromedp.Poll[chromedp.Void](`!document.querySelector('[data-cui-widget="dlg"]')`, chromedp.WithPollingTimeout(5*time.Second)),
		chromedptest.EvalInto(`document.activeElement?.id || document.activeElement?.tagName || ''`, &activeAfterDetachedNav),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if activeAfterBackdrop == "page-landmark" {
		t.Errorf("backdrop click left focus on tabindex=-1 landmark %q", activeAfterBackdrop)
	}
	if activeAfterCloseClick != "trigger" {
		t.Errorf("pointer click on close button focused %q; want \"trigger\"", activeAfterCloseClick)
	}
	if activeAfterCloseKey != "trigger" {
		t.Errorf("keyboard Enter on close button focused %q; want \"trigger\"", activeAfterCloseKey)
	}
	if activeAfterDetachedNav == "page-landmark" {
		t.Errorf("close with detached trigger left focus on tabindex=-1 landmark %q", activeAfterDetachedNav)
	}
}
