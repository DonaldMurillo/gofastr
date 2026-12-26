package dev_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const deleteAnn = `<a href="/delete/ann">Delete</a>`

func zoned(v string) func(*swapBuild) { return markup(`<div id="zone">` + v + `</div>`) }

// Every way a page can name the record that an edit lands beside.
func TestHotSwapReadsWhoAPartIsAbout(t *testing.T) {
	t.Parallel()
	const acts = `<div id="acts" data-island="acts"><button>Follow</button>%</div>`
	const again = `document.querySelector('#acts').innerHTML = '<button>Follow</button>';`
	seeded := func(who, more string) string {
		return `<script type="application/json" id="gofastr-signals">{"who":"ann"}</script>` + who + more
	}
	refill := func(inner string) string {
		return fmt.Sprintf(`document.querySelector('#who').innerHTML = %q;`, inner)
	}
	var cases []swapCase
	for _, c := range []struct{ name, who, script string }{
		{"a live region", `<div id="who" aria-live="polite"><h2>ann</h2></div>`, refill(`<h2>yan</h2>`)},
		{"an output", `<output id="who">ann</output>`, refill(`yan`)},
		{"a picture that shows a signal", `<img id="who" alt="ann" data-cui-signal="who" data-cui-signal-mode="attr" data-cui-signal-attr="alt">`, `window.__gofastr.setSignal('who', 'yan');`},
		{"a link that shows a signal", `<a id="who" href="/people/ann" data-cui-signal="who" data-cui-signal-mode="attr" data-cui-signal-attr="href">Profile</a>`, `window.__gofastr.setSignal('who', '/people/yan');`},
		{"a srcset in a region", `<div id="who" data-island="who"><img alt="" srcset="data:,ann 1x"></div>`, refill(`<img alt="" srcset="data:,yan 1x">`)},
		{"a poster in a region", `<div id="who" data-island="who"><video poster="data:,ann"></video></div>`, refill(`<video poster="data:,yan"></video>`)},
	} {
		cases = append(cases, swapCase{name: c.name, first: zoned(c.who + strings.Replace(acts, "%", "", 1)), script: c.script + again, next: zoned(c.who + strings.Replace(acts, "%", deleteAnn, 1)), reload: "the page has changed "})
	}
	// Beside a timer that went on, the edit goes in.
	const timer = `<p id="who" role="timer">1</p>`
	cases = append(cases, swapCase{name: "a timer", first: zoned(timer + strings.Replace(acts, "%", "", 1)), script: refill("2") + again, next: zoned(timer + strings.Replace(acts, "%", deleteAnn, 1)), want: map[string]string{texts("#acts a"): "Delete"}})

	face := func(more string) string {
		return `<i class="face" style="background-image:url(data:,ann)"></i><b>x</b>` + more
	}
	dialog := func(more string) string {
		return `<p id="yan">yan</p><dialog><p id="zoe">zoe</p><b>x</b>` + more + `</dialog>`
	}
	terms := func(more string) string {
		return `<dl>` + repeated(replacer(`<dt>%</dt><dd>about %</dd>`+more), "zoe", "ann", "bob") + `</dl>`
	}
	rows := func(more string) string {
		return `<table>` + repeated(replacer(`<tr class="%"><td>%</td></tr>`+more), "zoe", "ann", "bob") + `</table>`
	}
	inert := func(more string) string {
		return `<h2 id="who">ann</h2><template><b>x</b>` + more + `</template>`
	}
	runSwapCases(t, append(cases, []swapCase{
		{name: "a picture in a style", first: zoned(face("")), script: `document.querySelector('.face').style.backgroundImage = 'url(data:,yan)';`, next: zoned(face(deleteAnn)), reload: "the page has changed i"},
		{name: "a picture that a script put in", first: zoned(`<img alt=""><b>x</b>`), script: `document.querySelector('#zone img').src = 'data:,yan';`, next: zoned(`<img alt=""><b>x</b>` + deleteAnn), reload: "the page has changed img"},
		{name: "an address that a script put in", first: zoned(`<a>Profile</a><b>x</b>`), script: `document.querySelector('#zone a').href = '/people/yan';`, next: zoned(`<a>Profile</a><b>x</b>` + deleteAnn), reload: "the page has changed a"},
		{name: "a key that a script changed", first: zoned(`<p data-user-id="ann">x</p><b>x</b>`), script: `document.querySelector('#zone p').dataset.userId = 'yan';`, next: zoned(`<p data-user-id="ann">x</p><b>x</b>` + deleteAnn), reload: "the page has changed p"},
		{name: "a signal that shows another record on what the edit changes", first: zoned(seeded(`<a data-cui-signal="who">ann</a>`, "")), script: `window.__gofastr.setSignal('who', 'yan');`, next: zoned(seeded(`<a data-cui-signal="who" href="/delete/ann">ann</a>`, "")), reload: "the page has changed a"},
		{name: "an element that a script moved into a dialog, for one it took out", first: zoned(dialog("")), script: `document.querySelector('#zoe').remove(); document.querySelector('dialog').prepend(document.querySelector('#yan'));`, next: zoned(dialog(`<a href="/delete/zoe">Delete</a>`)), reload: "the page has changed dialog"},
		{name: "a term that a script took out", first: zoned(terms("")), script: `const d = document.querySelectorAll('dt')[1]; d.nextSibling.remove(); d.remove();`, next: zoned(terms(`<dd><a href="/delete/%">Delete</a></dd>`)), reload: "the page has changed dl"},
		{name: "a row that a script took out", first: zoned(rows("")), script: `document.querySelector('.ann').remove();`, next: zoned(rows(`<tr><td><a href="/delete/%">Delete</a></td></tr>`)), reload: "the page has changed tbody"},
		{name: "a template beside another record", first: zoned(inert("")), script: `document.querySelector('#who').textContent = 'yan';`, next: zoned(inert(deleteAnn)), reload: "the page has changed h2#who"},
	}...))
}

// A record may change on the server between the page's load and the tab's own
// first look, and a region or a readout may be what names it.
func TestHotSwapSeesDataThatChangedAfterTheLoad(t *testing.T) {
	t.Parallel()
	var cases []swapCase
	for name, el := range map[string]string{
		"a polled region": `<div id="who" data-cui-poll="60s" data-cui-poll-src="/who">%</div>`,
		"an island":       `<div id="who" data-island="who">%</div>`,
		"a live region":   `<div id="who" aria-live="polite">%</div>`,
		"a signal":        `<div id="who" data-cui-signal="who">%</div>`,
	} {
		page := func(who, more string) string {
			return `<div id="zone">` + strings.Replace(el, "%", who, 1) + `<p>x` + strings.Replace(more, "%", who, 1) + `</p></div>`
		}
		cases = append(cases, swapCase{name: name, first: func(b *swapBuild) { b.raw = afterTheLoad(page("ann", ""), page("yan", "")) }, next: markup(page("yan", `<a href="/delete/%">Delete</a>`)),
			reload: "two renders of the last build differ in div#who", want: map[string]string{texts("#zone > *"): "yan,xDelete"}})
	}
	runSwapCases(t, cases)

	t.Run("a page that Back shows again", func(t *testing.T) {
		var who atomic.Value
		who.Store("ann")
		page := func(more string) func() string {
			return func() string {
				return strings.ReplaceAll(`<div id="zone"><div id="who" data-island="who">%</div><p>x`+more+`</p></div>`, "%", who.Load().(string))
			}
		}
		b := firstBuild()
		b.raw = page("")
		s := newSwapSite(t, b)
		s.do("go", chromedp.Click(chromedp.CSS("#to-other")))
		s.wait(`document.querySelector('h1').textContent === 'Other' && window.__gofastrLiveReload.ready`)
		who.Store("yan")
		s.do("back", chromedp.Evaluate[chromedp.Void](`history.back()`))
		s.wait(`document.querySelector('#who')?.textContent === 'ann'`)
		s.wait(`!window.__gofastrLiveReload.ready`)
		s.wait(`window.__gofastrLiveReload.ready`)
		b.raw = page(`<a href="/delete/%">Delete</a>`)
		s.reloadTo(b, "two renders of the last build differ in div#who")
		s.want(`document.querySelector('#zone a').getAttribute('href')`, "/delete/yan")
	})
}

// An address or a text that reads like an id the page counts is not one.
func TestHotSwapHidesNoCountInWhatThePageSays(t *testing.T) {
	t.Parallel()
	pages := func() func(more string) func(*swapBuild) {
		var renders atomic.Int64
		return func(more string) func(*swapBuild) {
			return func(b *swapBuild) {
				b.raw = func() string {
					return fmt.Sprintf(`<div id="zone"><button aria-describedby="order-%[1]d">?</button><i id="order-%[1]d">Help</i><p>`, renders.Add(1)) + more + `</p></div>`
				}
			}
		}
	}
	var cases []swapCase
	for name, tpl := range map[string]string{
		"links":    `<a href="/orders/order-%">order-%</a>`,
		"pictures": `<i style="background: url(/order-%.png)"></i>`,
		"names":    `<input name="order-%"><b data-id="order-%"></b><input type="checkbox" value="order-%">`,
		"labels":   `<img src="data:," alt="order-%"><b title="order-%" aria-label="order-%"></b>`,
	} {
		show := func(ns ...string) (out string) {
			for _, n := range ns {
				out += strings.ReplaceAll(tpl, "%", n)
			}
			return out
		}
		page := pages()
		cases = append(cases, swapCase{name: name + " that the edit changes", first: page(show("1")), next: page(show("2")), want: map[string]string{`document.querySelector('#zone p').innerHTML`: show("2")}})
		page = pages()
		cases = append(cases, swapCase{name: name + " that the edit brings", first: page(""), next: page(show("4", "5", "6")), want: map[string]string{`document.querySelector('#zone p').innerHTML`: show("4", "5", "6")}})
	}
	runSwapCases(t, cases)

	t.Run("a field renamed after the edit that brought it", func(t *testing.T) {
		field := func(id string) string {
			return strings.ReplaceAll(`<input id="order-%" name="order-%"><a href="/help/order-%">?</a>`, "%", id)
		}
		b := firstBuild()
		page := pages()
		page("")(&b)
		s := newSwapSite(t, b)
		for _, id := range []string{"phone", "mobile"} {
			page(field(id))(&b)
			s.swapTo(b)
			s.want(`['id', 'name'].map((n) => document.querySelector('#zone input').getAttribute(n)).join() + document.querySelector('#zone a').getAttribute('href')`, "order-"+id+",order-"+id+"/help/order-"+id)
		}
	})
}

// What the browser or a component read once, when the page loaded.
func TestHotSwapReloadsForWhatIsReadOnce(t *testing.T) {
	t.Parallel()
	plan := func(more string) func(*swapBuild) {
		return zoned(`<select name="plan"><option>free</option><option` + more + `>team</option></select>` + string(ui.ConditionalField(ui.ConditionalFieldConfig{WhenName: "plan", WhenValue: "team", Children: []render.HTML{render.Text("Seats")}})))
	}
	based := func(href string) func(*swapBuild) {
		return func(b *swapBuild) {
			b.head = `<base href="` + href + `">`
			b.raw = fixed(`<a id="rel" href="more">more</a>`)
		}
	}
	worker := func(word string) func(*swapBuild) {
		return func(b *swapBuild) {
			b.head = `<script type="module" src="/w.js"></script>`
			b.files = map[string]string{"/w.js": `new Worker('/job.js')`, "/job.js": `self.word = '` + word + `'`}
		}
	}
	runSwapCases(t, []swapCase{
		{name: "a choice that shows a part", first: plan(""), next: plan(" selected"), reload: "the field plan, which shows or hides a part of the page, starts with another value", want: map[string]string{`document.querySelector('[data-hui-when]').checkVisibility()`: "true"}},
		{name: "the base address", first: based("/x/"), next: based("/y/"), reload: "the <base> of the page changed", want: map[string]string{`new URL(document.querySelector('#rel').href).pathname`: "/y/more"}},
		{name: "a worker's script", first: worker("one"), script: `return new Promise((done) => setTimeout(done, 500));`, next: worker("two"), reload: "/job.js changed"},
	})
	t.Run("not for a picture of a page the tab has left", func(t *testing.T) {
		b := firstBuild()
		b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), drawing("a")
		s := newSwapSite(t, b)
		s.wait(`performance.getEntriesByName(location.origin + '/pic.svg').length`)
		s.do("follow the link", chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")))
		s.mark()
		b.mount, b.title = drawing("b"), "edited"
		s.swapTo(b)
	})
}

// One reload a build is for each address: Back may bring a page of an older
// build out of the browser's cache.
func TestReloadsEachAddressOnce(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.header = http.Header{"Cache-Control": {"private, max-age=60"}}
	s := newSwapSite(t, b)
	s.do("load the other page", chromedp.Evaluate[chromedp.Void](`location.href = '/other'`), chromedp.WaitReady(chromedp.CSS("#panel")))
	s.mark()
	b.greeting, b.js = "edited", "window.__extra = 2;"
	s.reloadTo(b, "changed")
	s.wait(`window.__gofastrLiveReload?.ready`)
	s.do("back", chromedp.Evaluate[chromedp.Void](`setTimeout(() => history.back()); undefined`))
	s.wait(`document.querySelector('#greeting')?.textContent === 'edited'`)
}

func TestLiveReloadWaitsForItsOwnReload(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	b.greeting, b.js = "edited", "window.__extra = 2;"
	h := b.handler(t)
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.Header.Get("Sec-Fetch-Mode") == "navigate" {
			time.Sleep(time.Second)
		}
		h.ServeHTTP(w, r)
	}))
	// The page that goes keeps what it says to its last moment.
	s.do("listen", chromedp.Evaluate[chromedp.Void](`setInterval(() => { const l = window.__gofastrLiveReload; if (l.waiting) window.__waited = true; else if (window.__waited) sessionStorage.setItem('early', document.querySelector('#greeting').textContent); }, 5); undefined`))
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.want(`String(sessionStorage.getItem('early'))`, "null")
	s.want(`document.querySelector('#greeting').textContent`, "edited")
}
