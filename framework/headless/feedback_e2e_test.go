package headless

// Browser coverage for headless-feedback's retry: a 2xx from the
// health endpoint reports recovery and hides the offline banner; a
// failed probe leaves it shown. Same harness as behavior_e2e_test.go.

import (
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"
)

func offlineBannerPage() string {
	return `<div id="wrap" data-hui-system="" data-hui-system-id="net"
		data-hui-system-offline="" hidden="" role="alert">
	<p>Connection lost</p>
	<div><a href="/__hui/health" data-hui-network-retry="">Retry now</a></div>
</div>`
}

func TestE2E_NetworkRetry2xxHidesTheBanner(t *testing.T) {
	t.Parallel()
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	}
	b := startBehaviorServer(t, offlineBannerPage(), extra)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the offline banner marker never loaded headless-feedback")
	}
	// Show the banner (the module's own offline visibility follows the
	// connection report; the manual API is the test's path to "down").
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`window.__gofastr.networkStatus.reportFailure()`),
		chromedp.Evaluate[chromedp.Void](`document.getElementById('wrap').hidden = false`),
	); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-network-retry]').click()`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('wrap').hidden`) {
		t.Fatal("a 2xx from the health endpoint did not hide the banner")
	}
}

func TestE2E_NetworkRetryFailedProbeLeavesItShown(t *testing.T) {
	t.Parallel()
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusServiceUnavailable)
		})
	}
	b := startBehaviorServer(t, offlineBannerPage(), extra)
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the offline banner marker never loaded headless-feedback")
	}
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('wrap').hidden = false; document.querySelector('[data-hui-network-retry]').click()`),
	); err != nil {
		t.Fatal(err)
	}
	var hidden bool
	if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.getElementById('wrap').hidden`, &hidden)); err != nil {
		t.Fatal(err)
	}
	if hidden {
		t.Fatal("a failed health probe hid the banner — the connection is still down")
	}
}

// While the retry probe is in flight the banner root says
// data-state="checking" (the state ui.NetworkRetryBanner's sheet
// styles as busy) and the link is aria-busy; a second click meanwhile
// fires no second probe; both clear when the probe settles.
func TestE2E_NetworkRetryMarksChecking(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var probes atomic.Int32
	extra := func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) {
			probes.Add(1)
			select {
			case <-release:
			case <-r.Context().Done():
			}
			w.WriteHeader(http.StatusServiceUnavailable)
		})
	}
	b := startBehaviorServer(t, offlineBannerPage(), extra)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the offline banner marker never loaded headless-feedback")
	}
	const link = `document.querySelector('[data-hui-network-retry]')`
	if err := chromedp.Do(ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('wrap').hidden = false; `+link+`.click()`),
	); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.getElementById('wrap').getAttribute('data-state') === 'checking' && `+
		link+`.getAttribute('aria-busy') === 'true'`) {
		t.Fatal("the banner did not say data-state=\"checking\" (and the link aria-busy) while the probe ran")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](link+`.click()`)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := probes.Load(); n != 1 {
		t.Errorf("a click while checking fired another probe: %d probes", n)
	}
	close(release)
	if !pollTrue(ctx, `!document.getElementById('wrap').hasAttribute('data-state') && !`+link+`.hasAttribute('aria-busy')`) {
		t.Fatal("data-state and aria-busy did not clear when the probe settled")
	}
	if !pollTrue(ctx, `!document.getElementById('wrap').hidden`) {
		t.Fatal("a failed probe hid the banner")
	}
}

// A toast the module builds from a response header says its tone the
// way a server-rendered one does: the word comes from the stack's
// Strings, read and not shown, before the title. With no template on
// the page the row is bare hooks and no glyph, so the icon part goes
// and the title follows the tone word.
func TestE2E_RuntimeToastSaysItsTone(t *testing.T) {
	t.Parallel()
	b := startBehaviorServer(t, string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications"}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the stack marker never loaded headless-feedback")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.toast({variant:'success', title:'Saved', body:'Your changes are persisted.'})`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(function(){var s=document.querySelector('[data-hui-toast-stack] [data-hui-toast-tone]');`+
		`var n=s&&s.nextElementSibling;`+
		`return !!s && s.textContent==='Success: ' && !!n && n.hasAttribute('data-hui-toast-title') && n.textContent==='Saved'`+
		` && s.parentElement.className==='' && s.parentElement.querySelector('[data-hui-toast-icon]')===null;})()`) {
		t.Fatal("a runtime toast did not say its tone before its title, bare of classes and icon")
	}
}

// probeToastClasses is a kit's class map as a rig sees it: the
// template carries these, the module copies them onto the row it
// clones, and no class literal exists in the module.
var probeToastClasses = Classes{
	PartToastItem: "item", PartRoot: "row", PartToastToneWord: "tone", PartIcon: "ico",
	PartTitle: "ttl", PartBody: "bdy", PartDismiss: "dis", PartToastAction: "act",
	"root--success": "row--success", "root--danger": "row--danger",
}

// toastStackWithTemplate renders a stack carrying the row template
// the way preset's slot does for a kit that registered one.
func toastStackWithTemplate() string {
	return string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications", Toasts: []render.HTML{
		ToastTemplate(ToastTemplateProps{Glyphs: map[string]string{"success": "✓", "danger": "✕"}}, probeToastClasses),
	}}, nil))
}

// A toast the module builds wears the template's skin: the item and
// root classes, the tone's variant class, the glyph, and the dismiss
// label from the stack's Strings. A part with nothing to say is gone.
func TestE2E_RuntimeToastWearsTheTemplate(t *testing.T) {
	t.Parallel()
	b := startBehaviorServer(t, toastStackWithTemplate())
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the stack marker never loaded headless-feedback")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.toast({variant:'success', title:'Saved'})`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(function(){var r=document.querySelector('[data-hui-toast-stack] [data-hui-toast-id] [data-hui-toast]');`+
		`if(!r) return false; var ico=r.querySelector('[data-hui-toast-icon]'); var d=r.querySelector('[data-hui-toast-dismiss]');`+
		`return r.className==='row row--success' && r.parentElement.className==='item' && r.getAttribute('role')==='status'`+
		` && !!ico && ico.textContent==='✓' && ico.className==='ico'`+
		` && r.querySelector('[data-hui-toast-title]').textContent==='Saved' && r.querySelector('[data-hui-toast-body]')===null`+
		` && !!d && d.getAttribute('aria-label')==='Dismiss: Saved';})()`) {
		var stack string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(document.querySelector('[data-hui-toast-stack]')||{}).outerHTML || ''`, &stack))
		t.Fatalf("a runtime toast did not wear the template's classes, glyph and dismiss label; the stack holds:\n%s", stack)
	}
}

// A toast's action is a button labelled as asked, wearing the
// template's class and only the action's data-cui-rpc* wiring (any
// other attribute it names is dropped). Pressing it closes the row; a
// toast with no action draws no button.
func TestE2E_RuntimeToastAction(t *testing.T) {
	t.Parallel()
	b := startBehaviorServer(t, toastStackWithTemplate())
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the stack marker never loaded headless-feedback")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.toast({variant:'success', title:'Plain'});`+
			`window.__gofastr.toast({variant:'success', title:'Empty', action:{label:'Broken', attrs:{'data-cui-rpc':''}}});`+
			`window.__gofastr.toast({variant:'success', title:'Deleted', action:{label:'Undo', attrs:{`+
			`'data-cui-rpc':'/undo', 'data-cui-rpc-method':'POST', 'data-cui-rpc-signal':'result', 'onclick':'window.__bad=1', 'data-cui-signal-set':'x', 'class':'evil'}}})`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `(function(){var rows=document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]');`+
		`if(rows.length!==3) return false;`+
		`if(rows[0].querySelector('[data-hui-toast-action]')!==null) return false;`+
		`if(rows[1].querySelector('[data-hui-toast-action]')!==null) return false;`+
		`var a=rows[2].querySelector('[data-hui-toast-action]');`+
		`return !!a && a.tagName==='BUTTON' && a.type==='button' && a.textContent==='Undo' && a.className==='act' && !a.hidden`+
		` && a.getAttribute('data-cui-rpc')==='/undo' && a.getAttribute('data-cui-rpc-method')==='POST'`+
		` && a.getAttribute('data-cui-rpc-signal')==='result' && !a.hasAttribute('onclick') && !a.hasAttribute('data-cui-signal-set');})()`) {
		var stack string
		_ = chromedp.Do(ctx, chromedptest.EvalInto(`(document.querySelector('[data-hui-toast-stack]')||{}).outerHTML || ''`, &stack))
		t.Fatalf("the action toast did not draw one labelled button with only its rpc wiring; the stack holds:\n%s", stack)
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.querySelector('[data-hui-toast-action]').click()`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, `document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]').length===2`) {
		t.Fatal("pressing the action did not close its row")
	}
}

// The row that says no answer came to a submit stays until a later submit
// ends, then leaves by itself; another row is not touched.
func TestE2E_AnAnsweredSubmitClosesTheLostRow(t *testing.T) {
	t.Parallel()
	b := startBehaviorServer(t, toastStackWithTemplate())
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the stack marker never loaded headless-feedback")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`window.__gofastr.toast({variant:'error', title:'No answer', ttl:300, lost:true}); window.__gofastr.toast({title:'Other', ttl:0});`)); err != nil {
		t.Fatal(err)
	}
	const rows = `document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]')`
	if !pollTrue(ctx, rows+`.length===2`) {
		t.Fatal("the two rows never showed")
	}
	if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](
		`document.body.dispatchEvent(new CustomEvent('gofastr:formresult', {bubbles:true, detail:{ok:true}}))`)); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, rows+`.length===1 && `+rows+`[0].textContent.includes('Other')`) {
		t.Fatal("the row about the lost submit is still there after a later one was answered")
	}
}

// A server-rendered toast with a lifetime leaves when it is over: the
// module arms the row it did not build.
func TestE2E_ServerToastWithATTLLeaves(t *testing.T) {
	t.Parallel()
	row := Toast(ToastProps{Tone: "info", Title: "Build started", TTLMS: 300}, nil)
	b := startBehaviorServer(t, string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications",
		Toasts: []render.HTML{row}}, nil)))
	ctx := behaviorPage(t, b)
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the stack marker never loaded headless-feedback")
	}
	if !pollTrue(ctx, `document.querySelector('[data-hui-toast]') === null`) {
		t.Fatal("a server-rendered toast with a lifetime never left")
	}
}

// A toast's clock stays stopped while focus is on its action, even
// when the pointer leaves the row, and focus leaving re-arms exactly
// one timer: a second arm used to orphan the first, which then
// dismissed the row while the reader was still on it.
func TestE2E_ToastHoldsWhileFocused(t *testing.T) {
	t.Parallel()
	b := startBehaviorServer(t, toastStackWithTemplate()+`<button id="out">out</button>`)
	ctx := behaviorPage(t, b)
	// A background headless tab has no page focus, so a scripted
	// .focus() moves activeElement without firing focusin. Emulating
	// focus makes it fire, the way it does in a focused window.
	if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true})); err != nil {
		t.Fatal(err)
	}
	if !pollTrue(ctx, controlsLoadedExpr(FeedbackBehaviorName)) {
		t.Fatal("the stack marker never loaded headless-feedback")
	}
	var id string
	if err := chromedp.Do(ctx, chromedptest.EvalInto(
		`window.__gofastr.toast({variant:'success', title:'Deleted', ttl:600, action:{label:'Undo', attrs:{'data-cui-rpc':'/undo'}}})`, &id)); err != nil {
		t.Fatal(err)
	}
	timer := `window.__gofastr._toastTimers.get(` + "`" + id + "`" + `).timer`
	steps := []struct{ js, want, why string }{
		{`document.querySelector('[data-hui-toast-action]').focus()`, `=== 0`, "focus on the action did not stop the clock"},
		{`(function(){var r=document.querySelector('[data-hui-toast-id]');r.dispatchEvent(new MouseEvent('mouseenter'));r.dispatchEvent(new MouseEvent('mouseleave'));})()`, `=== 0`, "the pointer leaving restarted the clock while focus was on the action"},
		{`document.getElementById('out').focus(); window.__t1 = ` + timer, `!== 0`, "focus leaving the row did not re-arm the clock"},
		{`document.querySelector('[data-hui-toast-id]').dispatchEvent(new MouseEvent('mouseleave'))`, `=== window.__t1`, "a second leave armed another timer over the first"},
	}
	for _, s := range steps {
		if err := chromedp.Do(ctx, chromedp.Evaluate[chromedp.Void](s.js)); err != nil {
			t.Fatal(err)
		}
		var ok bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(timer+` `+s.want, &ok)); err != nil {
			t.Fatal(err)
		}
		if !ok {
			t.Fatal(s.why)
		}
	}
}
