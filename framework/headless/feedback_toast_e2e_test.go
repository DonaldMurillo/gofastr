package headless

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

var probeToastClasses = Classes{
	PartToastItem: "item", PartRoot: "row", PartToastToneWord: "tone", PartIcon: "ico",
	PartTitle: "ttl", PartBody: "bdy", PartDismiss: "dis", PartToastAction: "act",
	"root--success": "row--success", "root--danger": "row--danger",
}

func offlineBannerPage() string {
	return `<div id="wrap" data-hui-system="" data-hui-system-id="net" data-hui-system-offline="" hidden="" role="alert"><p>Connection lost</p><div><a href="/__hui/health" data-hui-network-retry="">Retry now</a></div></div>`
}

func toastStackWithTemplate() string {
	return string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications", Toasts: []render.HTML{
		ToastTemplate(ToastTemplateProps{Glyphs: map[string]string{"success": "✓", "danger": "✕"}}, probeToastClasses),
	}}, nil))
}

func enableFocusEmulation(t *testing.T, ctx context.Context) {
	t.Helper()
	chromedptest.MustDo(t, ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}))
}

func focusEmulatedToastPage(t *testing.T, body string) context.Context {
	t.Helper()
	ctx := openBehavior(t, body, FeedbackBehaviorName)
	enableFocusEmulation(t, ctx)
	return ctx
}

// --- Network retry & Runtime Toast ---

func TestE2E_NetworkRetry2xxHidesTheBanner(t *testing.T) {
	_, ctx := openBehaviorMux(t, offlineBannerPage(), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	}, FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.networkStatus.reportFailure(); document.getElementById('wrap').hidden = false; document.querySelector('[data-hui-network-retry]').click()`)
	mustPoll(t, ctx, `document.getElementById('wrap').hidden`, "2xx health probe did not hide banner")
}

func TestE2E_NetworkRetryFailedProbeLeavesItShown(t *testing.T) {
	_, ctx := openBehaviorMux(t, offlineBannerPage(), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	}, FeedbackBehaviorName)
	mustEval(t, ctx, `document.getElementById('wrap').hidden = false; document.querySelector('[data-hui-network-retry]').click()`)
	if evalBool(t, ctx, `document.getElementById('wrap').hidden`) {
		t.Fatal("failed health probe hid banner")
	}
}

func TestE2E_NetworkRetryMarksChecking(t *testing.T) {
	release := make(chan struct{})
	var probes atomic.Int32
	_, ctx := openBehaviorMux(t, offlineBannerPage(), func(mux *http.ServeMux) {
		mux.HandleFunc("/__hui/health", func(w http.ResponseWriter, r *http.Request) {
			probes.Add(1)
			awaitRelease(r, release)
			w.WriteHeader(http.StatusServiceUnavailable)
		})
	}, FeedbackBehaviorName)
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
	})
	const link = `document.querySelector('[data-hui-network-retry]')`
	mustEval(t, ctx, `document.getElementById('wrap').hidden = false; `+link+`.click()`)
	mustPoll(t, ctx, `document.getElementById('wrap').getAttribute('data-state') === 'checking' && `+link+`.getAttribute('aria-busy') === 'true'`, "banner did not mark checking/aria-busy")
	mustEval(t, ctx, link+`.click()`)
	time.Sleep(200 * time.Millisecond)
	if n := probes.Load(); n != 1 {
		t.Errorf("second click while checking fired %d probes", n)
	}
	close(release)
	mustPoll(t, ctx, `!document.getElementById('wrap').hasAttribute('data-state') && !`+link+`.hasAttribute('aria-busy')`, "checking state did not clear")
	mustPoll(t, ctx, `!document.getElementById('wrap').hidden`, "failed probe hid banner")
}

func TestE2E_RuntimeToastSaysItsTone(t *testing.T) {
	ctx := openBehavior(t, string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications"}, nil)), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'success', title:'Saved', body:'Your changes are persisted.'})`)
	mustPoll(t, ctx, `(function(){var s=document.querySelector('[data-hui-toast-stack] [data-hui-toast-tone]'); var n=s&&s.nextElementSibling; return !!s && s.textContent==='Success: ' && !!n && n.hasAttribute('data-hui-toast-title') && n.textContent==='Saved' && s.parentElement.className==='' && s.parentElement.querySelector('[data-hui-toast-icon]')===null;})()`,
		"runtime toast missing tone before title")
}

func TestE2E_RuntimeToastWearsTheTemplate(t *testing.T) {
	ctx := openBehavior(t, toastStackWithTemplate(), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'success', title:'Saved'})`)
	mustPoll(t, ctx, `(function(){var r=document.querySelector('[data-hui-toast-stack] [data-hui-toast-id] [data-hui-toast]'); if(!r) return false; var ico=r.querySelector('[data-hui-toast-icon]'), d=r.querySelector('[data-hui-toast-dismiss]'); return r.className==='row row--success' && r.parentElement.className==='item' && r.getAttribute('role')==='status' && !!ico && ico.textContent==='✓' && ico.className==='ico' && r.querySelector('[data-hui-toast-title]').textContent==='Saved' && r.querySelector('[data-hui-toast-body]')===null && !!d && d.getAttribute('aria-label')==='Dismiss: Saved';})()`,
		"runtime toast did not wear template")
}

func TestE2E_RuntimeToastAction(t *testing.T) {
	ctx := openBehavior(t, toastStackWithTemplate(), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'success', title:'Plain'});
		window.__gofastr.toast({variant:'success', title:'Empty', action:{label:'Broken', attrs:{'data-cui-rpc':''}}});
		window.__gofastr.toast({variant:'success', title:'Deleted', action:{label:'Undo', attrs:{'data-cui-rpc':'/undo', 'data-cui-rpc-method':'POST', 'data-cui-rpc-signal':'result', 'onclick':'window.__bad=1', 'data-cui-signal-set':'x', 'class':'evil'}}})`)
	mustPoll(t, ctx, `(function(){var rows=document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]'); if(rows.length!==3 || rows[0].querySelector('[data-hui-toast-action]')!==null || rows[1].querySelector('[data-hui-toast-action]')!==null) return false; var a=rows[2].querySelector('[data-hui-toast-action]'); return !!a && a.tagName==='BUTTON' && a.type==='button' && a.textContent==='Undo' && a.className==='act' && !a.hidden && a.getAttribute('data-cui-rpc')==='/undo' && a.getAttribute('data-cui-rpc-method')==='POST' && a.getAttribute('data-cui-rpc-signal')==='result' && !a.hasAttribute('onclick') && !a.hasAttribute('data-cui-signal-set');})()`,
		"action toast button contract mismatch")
	mustEval(t, ctx, `document.querySelector('[data-hui-toast-action]').click()`)
	mustPoll(t, ctx, `document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]').length===2`, "action click did not close row")
}

func TestE2E_AnAnsweredSubmitClosesTheLostRow(t *testing.T) {
	ctx := openBehavior(t, toastStackWithTemplate(), FeedbackBehaviorName)
	mustEval(t, ctx, `window.__gofastr.toast({variant:'error', title:'No answer', ttl:300, lost:true}); window.__gofastr.toast({title:'Other', ttl:0});`)
	const rows = `document.querySelectorAll('[data-hui-toast-stack] [data-hui-toast-id]')`
	mustPoll(t, ctx, rows+`.length===2`, "two rows never showed")
	mustEval(t, ctx, `document.body.dispatchEvent(new CustomEvent('gofastr:formresult', {bubbles:true, detail:{ok:true}}))`)
	mustPoll(t, ctx, rows+`.length===1 && `+rows+`[0].textContent.includes('Other')`, "lost row stayed after answered submit")
}

func TestE2E_ServerToastWithATTLLeaves(t *testing.T) {
	row := Toast(ToastProps{Tone: "info", Title: "Build started", TTLMS: 300}, nil)
	ctx := openBehavior(t, string(ToastStack(ToastStackProps{ID: "stack", Label: "Notifications", Toasts: []render.HTML{row}}, nil)), FeedbackBehaviorName)
	mustPoll(t, ctx, `document.querySelector('[data-hui-toast]') === null`, "server toast with TTL never left")
}

func TestE2E_ToastHoldsWhileFocused(t *testing.T) {
	ctx := focusEmulatedToastPage(t, toastStackWithTemplate()+`<button id="out">out</button>`)
	id := evalString(t, ctx, `window.__gofastr.toast({variant:'success', title:'Deleted', ttl:600, action:{label:'Undo', attrs:{'data-cui-rpc':'/undo'}}})`)
	timer := `window.__gofastr._toastTimers.get(` + "`" + id + "`" + `).timer`
	for _, s := range []struct{ js, want, why string }{
		{`document.querySelector('[data-hui-toast-action]').focus()`, `=== 0`, "focus did not pause timer"},
		{`(function(){var r=document.querySelector('[data-hui-toast-id]');r.dispatchEvent(new MouseEvent('mouseenter'));r.dispatchEvent(new MouseEvent('mouseleave'));})()`, `=== 0`, "pointer leave resumed while focused"},
		{`document.getElementById('out').focus(); window.__t1 = ` + timer, `!== 0`, "focus leave did not re-arm timer"},
		{`document.querySelector('[data-hui-toast-id]').dispatchEvent(new MouseEvent('mouseleave'))`, `=== window.__t1`, "second leave orphaned timer"},
	} {
		mustEval(t, ctx, s.js)
		if !evalBool(t, ctx, timer+` `+s.want) {
			t.Fatal(s.why)
		}
	}
}

// --- Bell, Toast Arrival, Focus, Island Focus, Live Regions ---

func TestBellKeepsLabelWithLiveCount(t *testing.T) {
	words := DefaultStrings()
	words.NotificationCount = "{{n}} pendientes"
	body := NotificationBell(NotificationBellProps{ID: "inbox", Href: "/inbox", Label: "Inbox", UnreadBind: &Bind{Signal: "inbox"}}, nil) +
		NotificationBell(NotificationBellProps{ID: "alerts", Href: "/alerts", Label: "Alerts {{n}} & news", UnreadCount: 7, UnreadBind: &Bind{Signal: "alerts"}, Strings: words}, nil)
	ctx := openBehavior(t, string(body), BellBehaviorName)
	if !evalBool(t, ctx, `document.getElementById('inbox').getAttribute('aria-label') === 'Inbox: 0 unread notifications' && document.getElementById('alerts').getAttribute('aria-label') === 'Alerts {{n}} & news: 7 pendientes'`) {
		t.Error("initial bell label mismatch")
	}
	mustEval(t, ctx, `window.__gofastr.setSignal('inbox', 23); window.__gofastr.setSignal('alerts', 0);`)
	mustPoll(t, ctx, `document.getElementById('inbox').getAttribute('aria-label') === 'Inbox: 23 unread notifications' && document.getElementById('alerts').getAttribute('aria-label') === 'Alerts {{n}} & news: 0 pendientes'`,
		"signal update broke bell label")
}

func TestServerToastArrivalHasLiveRole(t *testing.T) {
	stack := ToastStack(ToastStackProps{Label: "News", ID: "news"}, nil)
	rows := Toast(ToastProps{ID: "default", Title: "Saved"}, nil) +
		Toast(ToastProps{ID: "polite", Title: "Synced", Live: LivePolite}, nil) +
		Toast(ToastProps{ID: "assertive", Title: "Failed", Live: LiveAssertive}, nil)
	_, ctx := openBehaviorMux(t, string(stack), func(mux *http.ServeMux) {
		mux.HandleFunc("/news", func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(rows))
		})
	})
	mustEval(t, ctx, `fetch('/news').then(r => r.text()).then(m => document.getElementById('news').insertAdjacentHTML('beforeend', m))`)
	mustPoll(t, ctx, `document.querySelectorAll('#news [data-hui-toast]').length === 3`, "server toasts never arrived")
	if !evalBool(t, ctx, `['default', 'polite', 'assertive'].every(id => { const row = document.getElementById(id); return row.getAttribute('role') === (id === 'assertive' ? 'alert' : 'status') && !row.hasAttribute('aria-live'); }) && !document.getElementById('news').hasAttribute('aria-live')`) {
		t.Fatal("server toast lacks role-only live region")
	}
}

type toastFocusCase struct {
	name     string
	neighbor bool
	tabIndex string
}

func TestToastDismissRestoresFocus(t *testing.T) {
	for _, control := range []string{"dismiss", "action"} {
		for _, tc := range []toastFocusCase{{"external", false, "0"}, {"next", true, "0"}, {"programmatic", false, "-1"}} {
			t.Run(control+"/"+tc.name, func(t *testing.T) { toastDismissRestoresFocus(t, control, tc) })
		}
	}
}

func toastDismissRestoresFocus(t *testing.T, control string, tc toastFocusCase) {
	_, ctx := openBehaviorMux(t, `<button id="origin" tabindex="`+tc.tabIndex+`">Origin</button>`+toastStackWithTemplate(), func(mux *http.ServeMux) {
		mux.HandleFunc("/undo", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	}, FeedbackBehaviorName)
	enableFocusEmulation(t, ctx)
	mustEval(t, ctx, `document.getElementById('origin').focus();
		window.__firstToast = window.__gofastr.toast({title:'First', ttl:60000, action:{label:'Undo', attrs:{'data-cui-rpc':'/undo'}}});
		window.__firstRow = document.querySelector('[data-hui-toast-id="' + window.__firstToast + '"]');
		window.__firstTimer = window.__gofastr._toastTimers.get(window.__firstToast);`)
	if tc.neighbor {
		mustEval(t, ctx, `window.__nextToast = window.__gofastr.toast({title:'Next'});`)
	}
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`window.__firstRow.querySelector('[data-hui-toast-`+control+`]').focus()`),
		chromedptest.PressEnter(),
	)
	mustPoll(t, ctx, `!window.__firstRow.isConnected`, "toast did not leave")
	want := `document.activeElement === document.getElementById('origin')`
	if tc.neighbor {
		want = `document.activeElement === document.querySelector('[data-hui-toast-id="' + window.__nextToast + '"] [data-hui-toast-dismiss]')`
	}
	mustPollf(t, ctx, want, "focus dropped: %s", evalString(t, ctx, `document.activeElement.tagName`))
	mustPoll(t, ctx, `window.__firstTimer.timer === 0 && !window.__gofastr._toastTimers.has(window.__firstToast)`, "leaving toast timer rearmed")
}

func TestToastFocusSkipsUnavailableRows(t *testing.T) {
	ctx := focusEmulatedToastPage(t, toastStackWithTemplate())
	mustEval(t, ctx, `(() => {
		window.__previous = window.__gofastr.toast({title:'Previous'});
		const current = window.__gofastr.toast({title:'Current'});
		const next = window.__gofastr.toast({title:'Unavailable'});
		document.querySelector('[data-hui-toast-id="' + next + '"] button').disabled = true;
		const c = document.querySelector('[data-hui-toast-id="' + current + '"] [data-hui-toast-dismiss]');
		c.focus(); c.click();
	})()`)
	mustPoll(t, ctx, `document.activeElement === document.querySelector('[data-hui-toast-id="' + window.__previous + '"] [data-hui-toast-dismiss]')`, "did not skip unavailable next row")
}

func TestToastRemovalRespectsNewFocus(t *testing.T) {
	ctx := focusEmulatedToastPage(t, `<button id="origin">Origin</button><button id="other">Other</button>`+toastStackWithTemplate())
	mustEval(t, ctx, `(() => { document.getElementById('origin').focus();
		const id = window.__gofastr.toast({title:'Leaving'});
		window.__row = document.querySelector('[data-hui-toast-id="' + id + '"]');
		const d = window.__row.querySelector('[data-hui-toast-dismiss]');
		d.focus(); d.click(); document.getElementById('other').focus(); })()`)
	mustPoll(t, ctx, `!window.__row.isConnected && document.activeElement.id === 'other'`, "dismissal stole external focus")
	mustEval(t, ctx, `(() => { const id = window.__gofastr.toast({title:'Timed', ttl:50}); window.__timed = document.querySelector('[data-hui-toast-id="' + id + '"]'); })()`)
	mustPoll(t, ctx, `!window.__timed.isConnected && document.activeElement.id === 'other'`, "timed removal stole external focus")
}

func TestToastCapacityPreservesFocus(t *testing.T) {
	ctx := focusEmulatedToastPage(t, toastStackWithTemplate())
	mustEval(t, ctx, `document.querySelector('[data-cui-toast-stack]').setAttribute('data-hui-toast-max', '1');
		const id = window.__gofastr.toast({title:'First'});
		document.querySelector('[data-hui-toast-id="' + id + '"] [data-hui-toast-dismiss]').focus();
		window.__latest = window.__gofastr.toast({title:'Second'});`)
	mustPoll(t, ctx, `document.activeElement === document.querySelector('[data-hui-toast-id="' + window.__latest + '"] [data-hui-toast-dismiss]')`, "capacity eviction dropped focus")
}

type islandToastCase struct {
	name      string
	ttl       int
	moveFocus bool
	refuse    bool
}

func TestIslandToastReturnsFocus(t *testing.T) {
	for _, tc := range []islandToastCase{{name: "persistent"}, {name: "timed", ttl: 60000}, {name: "focus moved", moveFocus: true}, {name: "refused dismissal", refuse: true}} {
		t.Run(tc.name, func(t *testing.T) { islandToastReturnsFocus(t, tc) })
	}
}

func islandToastReturnsFocus(t *testing.T, tc islandToastCase) {
	requested, release := make(chan struct{}, 1), make(chan struct{}, 1)
	toast := Toast(ToastProps{ID: "server-toast", Title: "Saved", TTLMS: tc.ttl, DismissHref: "/dismiss", Island: Island{Endpoint: "/island/dismiss", Signal: "notices"}}, nil)
	region := render.HTML(`<div data-cui-signal="notices" data-cui-signal-mode="html">` + string(toast) + `</div>`)
	body := `<button id="origin">Origin</button><button id="other">Other</button>` + string(ToastStack(ToastStackProps{Label: "News", Toasts: []render.HTML{region}}, nil))
	_, ctx := openBehaviorMux(t, body, func(mux *http.ServeMux) {
		mux.HandleFunc("/island/dismiss", func(w http.ResponseWriter, r *http.Request) {
			requested <- struct{}{}
			<-release
			w.Header().Set("Content-Type", "text/html")
			if tc.refuse {
				http.Error(w, "dismissal refused", http.StatusConflict)
				return
			}
			w.WriteHeader(http.StatusOK)
		})
	}, FeedbackBehaviorName)
	t.Cleanup(func() { close(release) })
	enableFocusEmulation(t, ctx)
	chromedptest.MustDo(t, ctx,
		chromedp.Evaluate[chromedp.Void](`document.getElementById('origin').focus(); document.querySelector('#server-toast [data-hui-toast-dismiss]').focus()`),
		chromedptest.PressEnter(),
	)
	waitSignal(t, requested, 5*time.Second, "dismiss did not reach Island endpoint")
	want := "origin"
	if tc.moveFocus {
		want = "other"
		mustEval(t, ctx, `document.getElementById('other').focus()`)
	}
	release <- struct{}{}
	if tc.refuse {
		mustPoll(t, ctx, `window.__gofastr.getSignal('notices')?.ok === false`, "refused dismissal missing signal")
		mustPoll(t, ctx, `document.activeElement === document.querySelector('#server-toast [data-hui-toast-dismiss]')`, "refused dismissal moved focus")
		return
	}
	mustPoll(t, ctx, `!document.getElementById('server-toast')`, "Island response did not remove toast")
	mustPollf(t, ctx, `document.activeElement.id === '`+want+`'`, "Island dismissal focus = %s, want %s", evalString(t, ctx, `document.activeElement.tagName + '#' + document.activeElement.id`), want)
}

func TestRuntimeToastUsesRoleOnly(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"bare", string(ToastStack(ToastStackProps{Label: "Updates"}, nil))},
		{"template", toastStackWithTemplate()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := openBehavior(t, tc.body, FeedbackBehaviorName)
			if !evalBool(t, ctx, `['info', 'success', 'warning', 'danger'].every(variant => {
				const id = window.__gofastr.toast({variant, title: variant});
				const item = document.querySelector('[data-hui-toast-id="' + id + '"]');
				const row = item.querySelector('[data-hui-toast]') || item;
				return row.getAttribute('role') === (['warning', 'danger'].includes(variant) ? 'alert' : 'status') && !row.hasAttribute('aria-live');
			})`) {
				t.Fatal("runtime toast duplicates live semantics")
			}
		})
	}
}

func TestSortableLiveUsesRoleOnly(t *testing.T) {
	browser, _ := sortableServer(t, sortablePage(SortableItem{Key: "a", Label: "Alpha"}, SortableItem{Key: "b", Label: "Beta"}), false)
	ctx := behaviorPage(t, browser)
	mustPoll(t, ctx, modLoadedExpr(SortableListBehaviorName), "sortable did not load")
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.querySelector('[data-hui-sort-key="a"]').focus()`), pressKey(" "))
	if !evalBool(t, ctx, `(() => { const live = document.getElementById('hui-sortable-live'); return live?.getAttribute('role') === 'status' && !live.hasAttribute('aria-live'); })()`) {
		t.Fatal("sortable live region duplicates live semantics")
	}
}

// --- Table Select-All & Selection Digits ---

func TestE2E_SelectAllGovernsItsRows(t *testing.T) {
	box := func(v string) render.HTML {
		return Choice(ChoiceProps{Type: "checkbox", Name: "ids", Value: v, Label: "Select " + v}, nil)
	}
	table := func(id string, n int) string {
		rows := make([]Row, n)
		for i := range rows {
			v := id + string(rune('a'+i))
			rows[i] = Row{ID: v, Cells: map[string]render.HTML{"pick": box(v), "name": render.Text(v)}}
		}
		return string(Table(TableProps{ID: id, Columns: []Column{{Key: "pick", SelectAll: "ids"}, {Key: "name", Header: "Name"}}, Rows: rows}, nil))
	}
	ctx := openBehavior(t, table("one", 3)+table("two", 1), BehaviorName)
	state := func() map[string]any {
		return evalInto[map[string]any](t, ctx, `(() => {
			const all = document.querySelector('#one [data-hui-table-select-all]');
			const rows = [...document.querySelectorAll('#one input[name=ids]')].map(b => b.checked);
			return {checked: all.checked, mixed: all.indeterminate, rows: rows.join(','), other: document.querySelector('#two input[name=ids]').checked};
		})()`)
	}
	mustClick(t, ctx, `#one [data-hui-table-select-all]`)
	if g := state(); g["rows"] != "true,true,true" || g["checked"] != true || g["other"] != false {
		t.Fatalf("select-all check: %v", g)
	}
	mustClick(t, ctx, `#one input[value=oneb]`)
	if g := state(); g["checked"] != false || g["mixed"] != true {
		t.Fatalf("partial selection: %v", g)
	}
	mustClick(t, ctx, `#one input[value=oneb]`)
	if g := state(); g["checked"] != true || g["mixed"] != false {
		t.Fatalf("recheck last row: %v", g)
	}
	mustClick(t, ctx, `#one [data-hui-table-select-all]`)
	if g := state(); g["rows"] != "false,false,false" || g["checked"] != false || g["mixed"] != false {
		t.Fatalf("select-all clear: %v", g)
	}
}

func TestE2E_SelectionCountUsesPageDigits(t *testing.T) {
	sel := Selection(SelectionProps{Floating: true, Form: "bulk", Bar: render.HTML(`<form id="bulk"></form>`),
		Body: render.HTML(`<input type="checkbox" id="r1" name="ids" value="1" form="bulk">`)}, nil)
	ctx := openBehavior(t, string(sel), BehaviorName)
	chromedptest.MustDo(t, ctx, chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = 'ar-EG'`), chromedp.Click(chromedp.ID(`r1`)))
	mustPoll(t, ctx, `document.querySelector('[data-hui-selection-count]').textContent === (1).toLocaleString('ar-EG') && (1).toLocaleString('ar-EG') === '١'`,
		"selection count did not use ar-EG digits")
}

func TestSelectionInitialCountUsesTheReadersDigits(t *testing.T) {
	ctx := i18n.WithContext(context.Background(), i18n.Locale{Tag: "ar-EG"})
	if i18n.Number(ctx, 0) == "0" {
		t.Skip("number formatter writes ar-EG zero as 0")
	}
	h := Selection(SelectionProps{Floating: true, Strings: (*Strings)(nil).ForRequest(ctx),
		Bar: render.HTML(`<form id="bulk"></form>`), Body: render.HTML(`<input type="checkbox" form="bulk">`)}, nil)
	hasAll(t, h, `<span data-hui-selection-count="">`+i18n.Number(ctx, 0)+`</span>`)
}
