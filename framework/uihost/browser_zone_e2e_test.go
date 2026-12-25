package uihost

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/browserzone"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core/i18n"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

// zonePage shows a noon in the browser's zone, or in New York until it is known.
type zonePage struct {
	component.ContextOnly
	drawn  *atomic.Int32
	always string
	link   string
}

func (p *zonePage) RenderCtx(ctx context.Context) render.HTML {
	p.drawn.Add(1)
	z := browserzone.From(ctx)
	if z == nil || p.always != "" {
		z, _ = time.LoadLocation("America/New_York")
	}
	at := time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC).In(z).Format("15:04")
	return render.Join(render.Tag("p", map[string]string{"id": "at"}, render.Text(at)),
		render.Tag("a", map[string]string{"id": "next", "href": p.link}, render.Text("Next")), browserzone.Detect(z))
}

// A first visit from Berlin ends on Berlin times, drawn again once; a page that keeps its own zone
// is not drawn in a loop.
func TestBrowserZoneRedrawsThePageOnce(t *testing.T) {
	for _, c := range []struct{ name, always, want string }{{"follows", "", "13:00"}, {"keeps its own", "yes", "07:00"}} {
		t.Run(c.name, func(t *testing.T) {
			drawn := &atomic.Int32{}
			site := app.NewApp("zone")
			site.RegisterScreen(app.NewScreen("/", &zonePage{drawn: drawn, always: c.always}).WithTitle("Zone"), nil)
			mux := http.NewServeMux()
			ds := New(site)
			mux.Handle("/", ds)
			srv := httptest.NewServer(mux)
			t.Cleanup(srv.Close)
			ctx := chromedptest.Context(t)
			before := drawn.Load()
			var at, focused string
			if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Europe/Berlin"}), chromedp.Navigate(srv.URL+"/"),
				chromedp.Poll[chromedp.Void](`document.cookie.includes('gofastr_tz=Europe%2FBerlin') && document.getElementById('at')?.textContent === '`+c.want+`'`),
				chromedp.Sleep(500*time.Millisecond), chromedptest.EvalInto(`document.getElementById('at').textContent`, &at),
				chromedptest.EvalInto(`document.activeElement.tagName`, &focused)); err != nil {
				t.Fatal(err)
			}
			if at != c.want || drawn.Load()-before != 2 {
				t.Errorf("the page reads %q after %d draws, want %q after 2", at, drawn.Load()-before, c.want)
			}
			if focused != "BODY" {
				t.Errorf("the redraw moved focus to %s, which draws a ring round the page", focused)
			}
		})
	}
}

// A browser that changes zone before a client navigation ends on a page drawn in the new one.
func TestBrowserZoneRedrawsAPageItNavigatesTo(t *testing.T) {
	site := app.NewApp("zone")
	for _, path := range []string{"/", "/next"} {
		site.RegisterScreen(app.NewScreen(path, &zonePage{drawn: &atomic.Int32{}, link: "/next"}).WithTitle("Zone "+path), nil)
	}
	mux := http.NewServeMux()
	mux.Handle("/", New(site))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	zone := func(id string) chromedp.Action[chromedp.Void] {
		return chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: id})
	}
	reads := func(path, at string) chromedp.Action[chromedp.Void] {
		return chromedp.Poll[chromedp.Void](`location.pathname === '`+path+`' && document.getElementById('at')?.textContent === '`+at+`'`, chromedp.WithPollingTimeout(5*time.Second))
	}
	if err := chromedp.Do(chromedptest.Context(t), zone("Europe/Berlin"), chromedp.Navigate(srv.URL+"/"), reads("/", "13:00"),
		zone("America/New_York"), chromedp.Evaluate[chromedp.Void](`document.getElementById('next').click()`), reads("/next", "07:00")); err != nil {
		t.Fatal(err)
	}
}

// choicePage writes a noon and offers the reader both time choices.
type choicePage struct {
	component.ContextOnly
	def browserzone.Display
}

func (p choicePage) RenderCtx(ctx context.Context) render.HTML {
	ctx = browserzone.With(ctx, p.def)
	at := i18n.Time(ctx, browserzone.In(ctx, time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)), i18n.TimeShort)
	pick := func(id string, attrs map[string]string, values ...string) render.HTML {
		var opts []render.HTML
		for _, v := range values {
			opts = append(opts, render.Tag("option", map[string]string{"value": v}, render.Text(v)))
		}
		attrs["id"], attrs["aria-label"] = id, id
		return render.Tag("select", attrs, opts...)
	}
	return render.Join(render.Tag("p", map[string]string{"id": "at"}, render.Text(at)),
		pick("zone", browserzone.ZoneChoice(), "", "browser", "UTC", "Asia/Tokyo"),
		render.Tag("div", browserzone.HoursChoice(), pick("hours", map[string]string{}, "auto", "24")),
		render.Tag("button", map[string]string{"id": "other", "type": "button", "tabindex": "-1"}, render.Text("Other")),
		render.Tag("form", nil, render.VoidTag("input", map[string]string{"id": "name", "aria-label": "Name", "value": "Ada"})),
		render.HTML(strings.Repeat("<p>A line of the page.</p>", 60)),
		render.Tag("p", map[string]string{"id": "end"}, render.Text("The end.")),
		browserzone.Follow(ctx))
}

// choiceSite serves choicePage at / and /report to a browser in Berlin. A page asked for with the
// 24-hour clock and no zone chosen takes a while, and /broken takes a while to fail.
func choiceSite(t *testing.T, def browserzone.Display) (context.Context, string) {
	t.Helper()
	site := app.NewApp("choice")
	site.RegisterScreen(app.NewScreen("/", choicePage{def: def}).WithTitle("Choice"), nil)
	site.RegisterScreen(app.NewScreen("/report", choicePage{def: def}).WithTitle("Report"), nil)
	h := New(site)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if c := r.Header.Get("Cookie"); r.URL.Path == "/" && strings.Contains(c, "gofastr_hours=24") && !strings.Contains(c, "gofastr_zone=") {
			time.Sleep(600 * time.Millisecond)
		}
		if r.URL.Path == "/broken" {
			time.Sleep(600 * time.Millisecond)
			http.Error(w, "no", http.StatusServiceUnavailable)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	// Without focus emulation a headless page fires no focus events.
	if err := chromedp.Do(ctx, chromedptest.Send(emulation.SetFocusEmulationEnabled, emulation.SetFocusEmulationEnabledParams{Enabled: true}),
		chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Europe/Berlin"}),
		chromedp.Navigate(srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	return ctx, srv.URL
}

func until(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingTimeout(5*time.Second))
}

func reads(at string) chromedp.Action[chromedp.Void] {
	return until(`document.getElementById('at')?.textContent.replace('\u202f', ' ') === '` + at + `'`)
}

func holdsFocus(id string) chromedp.Action[chromedp.Void] {
	return until(`document.activeElement?.id === '` + id + `'`)
}

func run(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Evaluate[chromedp.Void](`(() => {` + js + `})()`)
}

func pick(id, value string) chromedp.Action[chromedp.Void] {
	return run(`const el = document.getElementById('` + id + `'); el.focus(); el.value = '` + value + `'; el.dispatchEvent(new Event('change', {bubbles: true}));`)
}

// Picking a zone or a clock redraws the page with it, a full load keeps it, and going back to the
// browser's zone follows the browser again.
func TestTimeChoiceRedrawsAndSticks(t *testing.T) {
	ctx, url := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"),
		pick("hours", "24"), reads("13:00"), holdsFocus("hours"),
		pick("zone", "Asia/Tokyo"), reads("21:00"), holdsFocus("zone"),
		chromedp.Navigate(url+"/"), reads("21:00"),
		pick("zone", "browser"), reads("13:00")); err != nil {
		t.Fatal(err)
	}
}

// A second choice made while the page is still being redrawn for the first one shows both.
func TestSecondTimeChoiceIsNotLost(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), pick("hours", "24"), pick("zone", "Asia/Tokyo"), reads("21:00"), holdsFocus("zone")); err != nil {
		t.Fatal(err)
	}
}

// A page kept for a return visit is drawn again after a choice.
func TestTimeChoiceReachesKeptPages(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report')`), reads("1:00 PM"),
		run(`__gofastr.navigate('/')`), until(`document.title.startsWith('Choice')`), reads("1:00 PM"),
		pick("hours", "24"), reads("13:00"),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report')`), reads("13:00")); err != nil {
		t.Fatal(err)
	}
}

// A reader who has moved on keeps the control they went to, and the first switch to the browser's
// zone draws the page once.
func TestTimeChoiceFocus(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), pick("hours", "24"), run(`document.getElementById('other').focus()`),
		reads("13:00"), holdsFocus("other"),
		// The router puts the focus in the fresh page, away from what it did not replace too.
		run(`const b = document.createElement('button'); b.id = 'bar'; b.append('Bar'); document.body.prepend(b);
			const el = document.getElementById('hours'); el.value = 'auto'; el.dispatchEvent(new Event('change', {bubbles: true})); b.focus();`),
		reads("1:00 PM"), holdsFocus("bar")); err != nil {
		t.Errorf("after moving on: %v", err)
	}
	tokyo, err := time.LoadLocation("Asia/Tokyo")
	if err != nil {
		t.Fatal(err)
	}
	ctx, _ = choiceSite(t, browserzone.Display{Zone: tokyo})
	if err := chromedp.Do(ctx, reads("9:00 PM"), run(`window.draws = 0; addEventListener('gofastr:navigate', () => window.draws++)`),
		pick("zone", "browser"), reads("1:00 PM"), chromedp.Sleep(400*time.Millisecond), holdsFocus("zone"), until(`window.draws === 1`)); err != nil {
		t.Errorf("first switch to the browser's zone: %v", err)
	}
}

// typeName edits the form's field, telling the page about it with the event named.
func typeName(event, v string) chromedp.Action[chromedp.Void] {
	return run(`const el = document.getElementById('name'); el.value = '` + v + `'; el.dispatchEvent(new Event('` + event + `', {bubbles: true}));`)
}

// A choice does not draw over a form with edits, one that puts back what the page came with too. The
// next page shows it, and so does this one once the edits are saved.
func TestTimeChoiceKeepsEdits(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	kept := func(name, at string) chromedp.Action[chromedp.Void] {
		return until(`document.getElementById('name').value === '` + name + `' && document.getElementById('at').textContent.replace('\u202f', ' ') === '` + at + `'`)
	}
	wait := chromedp.Sleep(900 * time.Millisecond)
	if err := chromedp.Do(ctx, reads("1:00 PM"), typeName("input", "Grace"), pick("hours", "24"), wait, kept("Grace", "1:00 PM"),
		// A reset another listener stops leaves the edits.
		run(`const f = document.querySelector('form'); f.addEventListener('reset', (e) => e.preventDefault(), {once: true}); f.reset();`),
		pick("zone", "UTC"), wait, kept("Grace", "1:00 PM"),
		run(`document.querySelector('form').dispatchEvent(new CustomEvent('gofastr:formresult', {bubbles: true, detail: {ok: true}}))`),
		pick("zone", "Asia/Tokyo"), reads("21:00"),
		typeName("change", "Ada"), pick("zone", "UTC"), wait, kept("Ada", "21:00"),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report')`), reads("12:00")); err != nil {
		t.Fatal(err)
	}
}

// A choice made while Back is still loading shows on that page, which stays where it was scrolled to,
// whatever was typed on the page left.
func TestTimeChoiceDuringBack(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), pick("hours", "24"), reads("13:00"),
		run(`location.hash = 'at'; scrollTo(0, 500)`), until(`scrollY === 500`), chromedp.Sleep(200*time.Millisecond),
		run(`__gofastr.navigate('/report')`), until(`document.title.startsWith('Report') && scrollY === 0`), typeName("input", "Grace"),
		run(`__gofastr.invalidate('*'); history.back()`), until(`location.pathname === '/' && document.title.startsWith('Report')`),
		pick("zone", "Asia/Tokyo"), until(`document.title.startsWith('Choice')`), reads("21:00"), chromedp.Sleep(200*time.Millisecond),
		until(`scrollY === 500`)); err != nil {
		t.Fatal(err)
	}
}

// A jump to a #fragment made while the page is being redrawn stays where it went.
func TestTimeChoiceDuringAJump(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), run(`location.hash = 'at'`), pick("hours", "24"),
		run(`document.getElementById('end').scrollIntoView(); location.hash = 'end'; window.jumped = scrollY`), until(`window.jumped > 100`),
		reads("13:00"), chromedp.Sleep(200*time.Millisecond), until(`scrollY === window.jumped`),
		// Any other refresh, and a page opened meanwhile, scroll to their fragment as before.
		run(`scrollTo(0, 0); __gofastr.refresh()`), until(`scrollY === window.jumped`),
		run(`scrollTo(0, 0)`), pick("hours", "24"), run(`__gofastr.navigate('/report#end')`),
		until(`document.title.startsWith('Report')`), chromedp.Sleep(200*time.Millisecond), until(`scrollY === window.jumped`)); err != nil {
		t.Fatal(err)
	}
}

// A choice made while a page that fails is loading shows on the page that stays.
func TestTimeChoiceDuringAFailedLoad(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), run(`__gofastr.navigate('/broken')`), pick("hours", "24"), reads("13:00")); err != nil {
		t.Fatal(err)
	}
}

// A redraw that fails leaves the next refresh of the page alone: it scrolls to its fragment and does
// not send the focus back to the choice.
func TestTimeChoiceAfterAFailedRedraw(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"),
		run(`window.online = window.fetch; window.fetch = () => Promise.reject(new TypeError('down'))`),
		pick("hours", "24"), until(`!!document.querySelector('.cui-nav-toast') && !document.documentElement.hasAttribute('aria-busy')`), reads("1:00 PM"),
		run(`window.fetch = window.online; document.activeElement.blur(); location.hash = 'end'; window.jumped = scrollY;`), until(`window.jumped > 100`),
		run(`scrollTo(0, 0); __gofastr.refresh()`),
		reads("13:00"), until(`scrollY === window.jumped`), chromedp.Sleep(200*time.Millisecond),
		until(`scrollY === window.jumped && document.activeElement?.id !== 'hours'`)); err != nil {
		t.Fatal(err)
	}
}

// keepsForm fails when a choice made after edit draws the page again.
func keepsForm(t *testing.T, ctx context.Context, name string, edit chromedp.Action[chromedp.Void]) {
	t.Helper()
	if err := chromedp.Do(ctx, reads("1:00 PM"), edit, run(`const was = __gofastr.refresh; __gofastr.refresh = () => { window.redrew = true; was(); }`),
		pick("hours", "24"), chromedp.Sleep(900*time.Millisecond), reads("1:00 PM"), until(`!window.redrew`)); err != nil {
		t.Errorf("%s: %v", name, err)
	}
}

// The edits a choice keeps include those in a field outside <main> whose form is inside it, those in
// another area the router fills, and those the leave guard knows of. A form in the lasting layout is not
// drawn over, so it holds nothing up.
func TestTimeChoiceKeepsEditsElsewhere(t *testing.T) {
	ctx, _ := choiceSite(t, browserzone.Display{})
	keepsForm(t, ctx, "field in the header", run(`document.querySelector('main form').id = 'f';
		const el = document.createElement('input'); el.setAttribute('form', 'f'); document.body.prepend(el);
		el.value = 'Grace'; el.dispatchEvent(new Event('input', {bubbles: true}));`))
	ctx, _ = choiceSite(t, browserzone.Display{})
	form := func(area string) chromedp.Action[chromedp.Void] {
		return run(`const [el, f, c] = ['div', 'form', 'input'].map((n) => document.createElement(n));
			el.setAttribute('` + area + `', 'side'); f.append(c); el.append(f); document.body.prepend(el);
			c.value = 'Grace'; c.dispatchEvent(new Event('input', {bubbles: true}));`)
	}
	for _, area := range []string{"data-cui-outlet", "data-cui-area", "data-cui-layout-slot"} {
		ctx, _ = choiceSite(t, browserzone.Display{})
		keepsForm(t, ctx, area, form(area))
	}
	ctx, _ = choiceSite(t, browserzone.Display{})
	if err := chromedp.Do(ctx, reads("1:00 PM"), form("data-lasting"), pick("hours", "24"), reads("13:00")); err != nil {
		t.Errorf("form in the lasting layout: %v", err)
	}
	ctx, _ = choiceSite(t, browserzone.Display{})
	keepsForm(t, ctx, "leave guard", run(`__gofastr._leaveGuard = {dirtyIn: () => document.body}`))
}

// What was typed or picked before the behaviour arrived is an edit too, and what the page came with is not.
func TestTimeChoiceKeepsEarlyEdits(t *testing.T) {
	const fields = `<form><input id="text" value="Ada"><input id="tick" type="checkbox"><textarea id="area">x</textarea>
		<input type="color" id="color"><input type="color" id="color2" value="#ABCDEF">
		<input type="range" id="range"><input type="range" id="range2" min="3" max="9" value="1"><input type="hidden" id="hid" value="1">
		<select id="one"><option disabled>-</option><option>a</option><option>b</option></select>
		<select id="set"><option>a</option><option selected>b</option></select>
		<select id="many" multiple><option selected>a</option><option>b</option><option selected>c</option></select>
		<select id="list" size="2"><option>a</option><option>b</option></select>
		<select id="group"><optgroup disabled><option>a</option></optgroup><option>b</option><option>c</option></select>
		<input name="reset" id="clash"></form>
		<input id="away" form="named" value="Ada"><form id="named"></form>`
	for _, c := range []struct {
		name, edit string
		kept       bool
	}{
		{"nothing", ``, false}, {"hidden", `$('hid').value = '2'`, false},
		{"text", `$('text').value = 'Grace'`, true}, {"tick", `$('tick').checked = true`, true}, {"area", `$('area').value = 'y'`, true},
		{"color", `$('color').value = '#112233'`, true}, {"color with a default", `$('color2').value = '#112233'`, true},
		{"range", `$('range').value = '7'`, true}, {"range with a default", `$('range2').value = '7'`, true},
		{"one", `$('one').value = 'b'`, true}, {"set", `$('set').value = 'a'`, true}, {"many", `$('many').options[1].selected = true`, true},
		{"list", `$('list').value = 'a'`, true}, {"group", `$('group').value = 'c'`, true}, {"away", `$('away').value = 'Grace'`, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			ctx := earlyEdit(t, fields, c.edit)
			want := "13:00"
			if c.kept {
				want = "1:00 PM"
			}
			if err := chromedp.Do(ctx, until(`!!__gofastr.loadedModules.browserzone`), pick("hours", "24"),
				chromedp.Sleep(700*time.Millisecond), reads(want)); err != nil {
				t.Errorf("want the page at %s: %v", want, err)
			}
		})
	}
}

// earlyEdit opens a page with fields that makes the edit, then says so, and only then gets the behaviour.
func earlyEdit(t *testing.T, fields, edit string) context.Context {
	t.Helper()
	edited := make(chan struct{})
	site := app.NewApp("early")
	site.RegisterScreen(app.NewScreen("/", earlyPage{fields: fields}).WithTitle("Early"), nil)
	h := New(site)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/edited" {
			close(edited)
			return
		}
		if strings.Contains(r.URL.Path, "browserzone") {
			select {
			case <-edited:
			case <-r.Context().Done():
			}
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	ctx := chromedptest.Context(t)
	if err := chromedp.Do(ctx, chromedptest.Send(page.AddScriptToEvaluateOnNewDocument, page.AddScriptToEvaluateOnNewDocumentParams{
		Source: `document.addEventListener('DOMContentLoaded', () => { const $ = (id) => document.getElementById(id); ` + edit + `; fetch('/edited'); })`,
	}), chromedp.Navigate(srv.URL+"/")); err != nil {
		t.Fatal(err)
	}
	return ctx
}

type earlyPage struct {
	component.ContextOnly
	fields string
}

func (p earlyPage) RenderCtx(ctx context.Context) render.HTML {
	return render.Join(choicePage{def: browserzone.Display{Zone: time.FixedZone("CET", 3600)}}.RenderCtx(ctx), render.HTML(p.fields))
}

// A page opened without a time learns the browser's zone when a poll brings the first one.
func TestPolledTimeLearnsTheZone(t *testing.T) {
	site := app.NewApp("polled")
	site.RegisterScreen(app.NewScreen("/", polledPage{}).WithTitle("Polled"), nil)
	h := New(site)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/rows" {
			h.ServeHTTP(w, r)
			return
		}
		ctx := browserzone.With(app.WithRequest(r.Context(), r), browserzone.Display{Hours: i18n.Hour24})
		at := i18n.Time(ctx, browserzone.In(ctx, time.Date(2026, 1, 5, 12, 0, 0, 0, time.UTC)), i18n.TimeShort)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(render.Join(render.Tag("p", map[string]string{"id": "at"}, render.Text(at)), browserzone.Follow(ctx))))
	}))
	t.Cleanup(srv.Close)
	if err := chromedp.Do(chromedptest.Context(t), chromedptest.Send(emulation.SetTimezoneOverride, emulation.SetTimezoneOverrideParams{TimezoneID: "Europe/Berlin"}),
		chromedp.Navigate(srv.URL+"/"),
		// Polls run five seconds apart at the least.
		chromedp.Poll[chromedp.Void](`document.getElementById('at')?.textContent === '13:00'`, chromedp.WithPollingTimeout(20*time.Second))); err != nil {
		t.Fatal(err)
	}
}

type polledPage struct{}

func (polledPage) Render() render.HTML {
	return render.Tag("div", map[string]string{"data-cui-poll": "5s", "data-cui-poll-src": "/rows"}, render.Text("Nothing yet."))
}
