package dev_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

type swapCase struct {
	name   string
	first  func(*swapBuild)
	script string
	next   func(*swapBuild)
	reload string
	want   map[string]string
}

func sameWidgets(t *testing.T, b swapBuild) swapBuild {
	t.Helper()
	first := firstBuild()
	req(t, b.panel == "" && !b.extra && !b.stuck && b.inModal == nil && b.modal == first.modal && b.pad == first.pad, "parallel case mutates widgets")
	return b
}

func runSwapCases(t *testing.T, cases []swapCase) {
	t.Helper()
	devEnv(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := firstBuild()
			tc.first(&b)
			s := newSwapSite(t, sameWidgets(t, b))
			if tc.script != "" {
				s.js(`(() => { ` + tc.script + ` })()`)
			}
			tc.next(&b)
			sameWidgets(t, b)
			if tc.reload == "" {
				s.swapTo(b)
			} else {
				s.reloadTo(b, tc.reload)
				s.wait(`document.querySelector('#greeting')`)
			}
			for expr, want := range tc.want {
				s.want(expr, want)
			}
		})
	}
}

func wmap(kv ...string) map[string]string {
	m := make(map[string]string, len(kv)/2)
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i]] = kv[i+1]
	}
	return m
}

func markup(v string) func(*swapBuild) { return func(b *swapBuild) { b.raw = fixed(v) } }
func texts(sel string) string {
	return `[...document.querySelectorAll('` + sel + `')].map((e) => e.textContent).join()`
}
func name(n string) string     { return `<span>` + n + `</span>` }
func withLink(n string) string { return name(n) + `<a href="/delete/` + n + `">Delete</a>` }
func note(word string) func(string) string {
	return func(n string) string { return name(n) + `<b>` + word + ` ` + n + `</b>` }
}
func people(row func(string) string, names ...string) string {
	return `<ul id="people">` + repeated(func(n string) string { return `<li>` + row(n) + `</li>` }, names...) + `</ul>`
}

func afterTheLoad(first, then string) func() string {
	var renders atomic.Int64
	return func() string {
		if renders.Add(1) == 1 {
			return first
		}
		return then
	}
}

func longTable(class string, rows int) string {
	var b strings.Builder
	b.WriteString(`<table id="long"><tbody>`)
	for i := range rows {
		fmt.Fprintf(&b, `<tr><td class="%s">cell %d</td></tr>`, class, i)
	}
	b.WriteString(`</tbody></table>`)
	return b.String()
}

func TestHotSwapEditsTheRightRow(t *testing.T) {
	t.Parallel()
	const links = `[...document.querySelectorAll('#people li')].map((x) => x.textContent + x.querySelector('a').getAttribute('href')).join()`
	const both = "annDelete/delete/ann,bobDelete/delete/bob"
	const kept = `window.__node = document.querySelector('.keep');`
	redraw := func(m string) string {
		return `document.querySelector('#people').innerHTML = ` + fmt.Sprintf("%q", m) + `;`
	}
	rwSpans := `document.querySelectorAll('#people span').forEach((x, i) => { x.firstChild.data = ['yan', 'zoe'][i]; });`
	runSwapCases(t, []swapCase{
		{"an element with an id, after another like it", markup(`<p class="keep" id="keep">one</p>`), kept, markup(`<p class="keep" id="new">one</p><p id="keep">two</p>`), "", wmap(`window.__node === document.querySelector('#keep')`, "true")},
		{"a form with the same fields, after another", markup(`<form class="keep"><input name="q"></form>`), kept, markup(`<form class="keep"><input name="nick"></form><form class="wide"><input name="q"></form>`), "", wmap(`window.__node === document.querySelector('form.wide')`, "true")},
		{"a paged list gets a link in each row", markup(people(name, "ann", "bob")), redraw(`<li><span>yan</span></li><li><span>zoe</span></li>`), markup(people(withLink, "ann", "bob")), "the page has changed", wmap(links, both)},
		{"rows the page rewrote in place get a link", markup(people(name, "ann", "bob")), rwSpans, markup(people(withLink, "ann", "bob")), "the page has changed span", wmap(links, both)},
		{"rows the page rewrote in place get an attribute", markup(people(func(n string) string { return name(n) + `<a>Delete</a>` }, "ann", "bob")), rwSpans, markup(people(withLink, "ann", "bob")), "the page has changed span", wmap(links, both)},
		{"rows that changed on the server right after the load", func(b *swapBuild) { b.raw = afterTheLoad(people(name, "12"), people(name, "13")) }, "", markup(people(withLink, "13")), "two renders of the last build differ in", wmap(links, "13Delete/delete/13")},
		{"other words in a row the page rewrote in place", markup(people(note("old"), "ann", "bob")), `document.querySelector('#people span').firstChild.data = 'yan';`, markup(people(note("new"), "ann", "bob")), "the page has changed span", wmap(texts("#people li"), "annnew ann,bobnew bob")},
		{"words the page rewrote in place", markup(`<p id="tip">one</p>`), `document.querySelector('#tip').firstChild.data = 'mine';`, markup(`<p id="tip">two</p>`), "the page has changed the text the edit touches", wmap(texts("#tip"), "two")},
		{"a list that already shows the new row", markup(people(name, "ann", "bob")), redraw(`<li><span>ann</span></li><li><span>bob</span></li><li><span>cid</span></li>`), markup(people(name, "ann", "bob", "cid")), "", wmap(texts("#people li"), "ann,bob,cid")},
		{"a list that already shows the new row, an edit beside it", markup(people(name, "ann", "bob") + `<b id="old">x</b>`), redraw(`<li><span>ann</span></li><li><span>bob</span></li><li><span>cid</span></li>`), markup(people(name, "ann", "bob", "cid") + `<b id="old">y</b>`), "", wmap(texts("#people li, #old"), "ann,bob,cid,y")},
		{"a list the page drew again unchanged, an edit beside it", markup(people(name, "ann", "bob") + `<b id="old">x</b>`), redraw(`<li><span>ann</span></li><li><span>bob</span></li>`), markup(people(name, "ann", "bob") + `<b id="old">y</b>`), "", wmap(texts("#people li, #old"), "ann,bob,y")},
		{"a list the page drew again unchanged", markup(people(name, "ann", "bob")), redraw(`<li><span>ann</span></li><li><span>bob</span></li>`), markup(people(withLink, "ann", "bob", "cid")), "", wmap(links, both+",cidDelete/delete/cid")},
		{"a row removed from a list the user sorted", markup(people(name, "ann", "bob", "cid")), `const l = document.querySelector('#people'); l.prepend(l.lastElementChild);`, markup(people(name, "ann", "bob")), "the page has changed ul#people", wmap(texts("#people li"), "ann,bob")},
		{"a row added to a list the page added to", markup(people(name, "ann")), `const l = document.querySelector('#people'), x = l.firstChild.cloneNode(true); x.textContent = 'mine'; l.append(x);`, markup(people(name, "ann", "bob")), "the page has changed ul#people", wmap(texts("#people li"), "ann,bob")},
		{"an edit to every row of a list the page added to", markup(people(name, "ann", "bob")), `const l = document.querySelector('#people'); l.append(l.firstChild.cloneNode(true));`, markup(people(withLink, "ann", "bob")), "the page has changed ul#people", wmap(links, both)},
		{"a removed part the page had sorted", markup(`<div id="box">` + people(name, "ann", "bob") + `</div>`), `const l = document.querySelector('#people'); l.prepend(l.lastElementChild);`, markup(`<div id="box"></div>`), "the page has changed what the edit removes from div#box", nil},
		{"a polled list that polled since", markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed">` + people(name, "ann", "bob") + `</div>`), redraw(`<li><span>ann</span></li><li><span>bob</span></li><li><span>cid</span></li>`), markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed">` + people(name, "ann", "bob", "dee") + `</div>`), "", wmap(texts("#people li"), "ann,bob,dee")},
		{"a part the page removed", markup(`<div id="box"><p id="gone">x</p></div>`), `document.querySelector('#gone').remove();`, markup(`<div id="box"><p id="gone">y</p></div>`), "the page has changed what the edit touches", wmap(texts("#gone"), "y")},
		{"a part the page removed, an edit elsewhere", markup(`<div id="box"><p id="gone">x</p><b>one</b></div>`), `document.querySelector('#gone').remove();`, markup(`<div id="box"><p id="gone">x</p><b>two</b></div>`), "", wmap(texts("#box"), "two")},
		{"a long table", markup(longTable("a", 600)), "", markup(longTable("b", 610)), "", wmap(`document.querySelectorAll('#long .b').length + '/' + document.querySelector('#long tr:last-child').textContent`, "610/cell 609")},
	})
}

func TestHotSwapEditsTheRecordItWasRenderedFor(t *testing.T) {
	t.Parallel()
	card := func(more string) func(string) string {
		return func(n string) string {
			return `<div class="card"><h2>` + n + `</h2>` + strings.ReplaceAll(more, "%", n) + `</div>`
		}
	}
	const link, plain = `<a href="/delete/%">Delete</a>`, `<b>x</b>`
	const cards = `[...document.querySelectorAll('.card')].map((x) => x.querySelector('h2').textContent + (x.querySelector('[href]')?.getAttribute('href') || '')).join()`
	const rename = `document.querySelectorAll('.card h2').forEach((x, i) => { x.firstChild.data = ['yan', 'zoe'][i]; });`
	const pollAttr = `data-cui-poll="60s" data-cui-poll-src="/feed"`
	in := func(attrs, inner string) string { return `<div id="part" ` + attrs + `>` + inner + `</div>` }
	refill := func(inner string) string {
		return `document.querySelector('#part').innerHTML = ` + fmt.Sprintf("%q", inner) + `;`
	}
	cases := []swapCase{
		{"records that are plain elements get a link", markup(repeated(card(plain), "ann", "bob")), rename, markup(repeated(card(plain+link), "ann", "bob")), "the page has changed h2", wmap(cards, "ann/delete/ann,bob/delete/bob")},
		{"records that are plain elements get an address", markup(repeated(card(`<a>Delete</a>`), "ann", "bob")), rename, markup(repeated(card(link), "ann", "bob")), "the page has changed h2", wmap(cards, "ann/delete/ann,bob/delete/bob")},
		{"records that are plain elements get a request", markup(repeated(card(`<button>x</button>`), "ann", "bob")), rename, markup(repeated(card(`<button data-cui-rpc="/delete/%">x</button>`), "ann", "bob")), "the page has changed h2", nil},
		{"a record alone in the page", markup(`<h2 id="who">ann</h2><p id="does"></p>`), `document.querySelector('#who').textContent = 'yan';`, markup(`<h2 id="who">ann</h2><p id="does"><a href="/delete/ann">Delete</a></p>`), "the page has changed h2#who", wmap(`document.querySelector('#who').textContent`, "ann")},
		{"a menu in a row", markup(`<table><tr><td class="who">ann</td><td><ul><li>Open</li></ul></td></tr></table>`), `document.querySelector('.who').firstChild.data = 'yan';`, markup(`<table><tr><td class="who">ann</td><td><ul><li>Open<a href="/delete/ann">Delete</a></li></ul></td></tr></table>`), "the page has changed td", nil},
		{"an address the page changed", markup(`<p><a id="go" href="/t/7">Open</a><b>x</b></p>`), `document.querySelector('#go').setAttribute('href', '/t/8');`, markup(`<p><a id="go" href="/t/7">Open</a><b>x</b><a href="/delete/7">Delete</a></p>`), "the page has changed a#go", nil},
		{"a record that changed on the server right after the load", func(b *swapBuild) { b.raw = afterTheLoad(card(plain)("12"), card(plain)("13")) }, "", markup(card(plain + link)("13")), "two renders of the last build differ in h2", wmap(cards, "13/delete/13")},
		{"a record that came right after the load", func(b *swapBuild) {
			b.raw = afterTheLoad(repeated(card(plain), "ann"), repeated(card(plain), "ann", "bob"))
		}, "", markup(repeated(card(plain+link), "ann", "bob")), "two renders of the last build differ in", nil},
		{"a record that went right after the load", func(b *swapBuild) {
			b.raw = afterTheLoad(repeated(card(plain), "ann", "bob"), repeated(card(plain), "ann"))
		}, "", markup(repeated(card(plain+link), "ann")), "two renders of the last build differ in", nil},
		{"an address that changed right after the load", func(b *swapBuild) {
			b.raw = afterTheLoad(`<p><a href="/t/7">Open</a></p>`, `<p><a href="/t/8">Open</a></p>`)
		}, "", markup(`<p><a href="/t/8">Open</a><a href="/delete/8">Delete</a></p>`), "two renders of the last build differ in a", nil},
		{"a text the page put in place of another", markup(`<p id="who">ann</p><p id="does"></p>`), `document.querySelector('#who').textContent = 'yan';`, markup(`<p id="who">ann</p><p id="does"><a href="/delete/ann">Delete</a></p>`), "the page has changed p#who", nil},
		{"a part the page filled with other tags", markup(in("", `<h2>ann</h2>`)), refill(`<h3>yan</h3>`), markup(in("", `<h2>ann</h2><a href="/delete/ann">Delete</a>`)), "the page has changed div#part", nil},
		{"a button that names another record", markup(card(`<button>Follow</button>`)("ann")), `document.querySelector('.card button').textContent = 'Following';`, markup(card(`<button>Follow</button>` + link)("ann")), "the page has changed button", nil},
		{"a readout that says something else now", markup(card(`<output>1</output>`)("ann")), `document.querySelector('.card output').textContent = '2';`, markup(card(`<output>1</output>` + link)("ann")), "", wmap(cards, "ann/delete/ann", texts(".card output"), "2")},
		{"an edit inside a readout that says something else now", markup(card(`<output>1</output>`)("ann")), `document.querySelector('.card output').textContent = '2';`, markup(card(`<output>1<i>%</i></output>`)("ann")), "the page has changed output", nil},
		{"a region that polled, an edit beside it", markup(in(pollAttr, `<p>ann</p>`) + plain), refill(`<p>yan</p>`), markup(in(pollAttr, `<p>ann</p>`) + plain + `<i id="new">new</i>`), "", wmap(texts("#part, #new"), "yan,new")},
		{"a region that polled, in a card that names another record", markup(card(in(pollAttr, `<p>one</p>`))("ann")), `document.querySelector('.card h2').firstChild.data = 'yan'; ` + refill(`<p>two</p>`), markup(card(in(pollAttr, `<p>one</p>`+link))("ann")), "the page has changed h2", nil},
		{"other words in a region that polled, in a card that names another record", markup(card(in(pollAttr, `<p>one</p>`))("ann")), `document.querySelector('.card h2').firstChild.data = 'yan'; ` + refill(`<p>two</p>`), markup(card(in(pollAttr, `<p>three</p>`))("ann")), "the page has changed h2", nil},
		{"something added to an empty element", markup(in("", "") + plain), refill(`<svg></svg>`), markup(in("", "") + plain + `<i id="new">new</i>`), "", wmap(texts("#new"), "new", `!!document.querySelector('#part svg')`, "true")},
		{"a server action's part that shows another record", markup(in(`data-cui-signal="who" data-cui-signal-mode="html"`, `<h2>ann</h2>`)), `window.__gofastr.setSignal('who', '<h2>yan</h2>');`, markup(in(`data-cui-signal="who" data-cui-signal-mode="html"`, `<h2>ann</h2><a href="/delete/ann">Delete</a>`)), "the page has changed div#part", wmap(texts("#part"), "annDelete")},
	}
	for kind, attrs := range map[string]string{"an island": `data-island="who"`, "a pushed island": `data-island="who" data-cui-push`, "a plain part": ``} {
		cases = append(cases, swapCase{kind + " that shows another record", markup(in(attrs, `<h2>ann</h2>`)), refill(`<h2>yan</h2>`), markup(in(attrs, `<h2>ann</h2><a href="/delete/ann">Delete</a>`)), "the page has changed div#part", wmap(texts("#part"), "annDelete")})
	}
	runSwapCases(t, cases)
}

func TestHotSwapKeepsWhatWasTyped(t *testing.T) {
	t.Parallel()
	const typed = `const n = document.querySelector('#nm'); n.focus(); n.value = 'typed'; n.setSelectionRange(1, 3);`
	const state = `(() => { const n = document.querySelector('#nm'); return [n.value, document.activeElement.id, n.selectionStart, n.selectionEnd].join('/'); })()`
	const field = `<label>Name <input id="nm" name="nm"></label>`
	const box = `<div class="box" style="height: 20px; width: 20px; overflow: auto"><p style="height: 200px; width: 200px">tall and wide</p></div>`
	const clobber = `<input name="id"><input name="children"><input name="attributes"><input name="className"><button name="reset">x</button>`
	const boxes = box + box + `<details><summary>a</summary>x</details><details><summary>b</summary>x</details><details open><summary>c</summary>x</details>`
	kept := wmap(state, "typed/nm/1/3")
	form := func(attrs, inner string) string { return `<form id="f"` + attrs + `>` + inner + `</form>` }
	pick := func(chosen, more string) string {
		return `<select id="sel"><option>red</option><option` + chosen + `>green</option><option>blue</option>` + more + `</select>`
	}
	long := make([]string, 601)
	for i := range long {
		long[i] = fmt.Sprintf("n%d", i)
	}
	qty := func(n string) string { return name(n) + `<input name="qty">` }
	allFields := `<input type="checkbox" id="c"><input type="radio" name="r" id="r1" checked><input type="radio" name="r" id="r2"><textarea id="t"></textarea>` + pick("", "")
	runSwapCases(t, []swapCase{
		{"a form gets a wrapper", markup(form("", field)), typed, markup(`<div class="box">` + form("", field) + `</div>`), "", kept},
		{"a form is wired differently", markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="a"`, field)), typed + `window.__form = document.querySelector('#f');`, markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="b"`, field)), "", wmap(state, "typed/nm/1/3", `window.__form.isConnected`, "false", `document.querySelector('#f').getAttribute('data-cui-rpc-signal')`, "b")},
		{"a form whose fields are named as properties", markup(form("", field+clobber)), typed, markup(`<div>` + form(` class="wide"`, field+clobber) + `</div>`), "", kept},
		{"a form gets one more button", markup(form(` action="/a"`, field+`<button>Save</button>`)), typed, markup(form(` action="/a"`, field+`<button>Save</button><button formaction="/b">Send</button><input type="hidden" name="more" value="1">`)), "", kept},
		{"a hidden field the page set", markup(form("", field+`<input type="hidden" name="who" value="">`)), typed + `document.querySelector('[name=who]').value = 'ann';`, markup(`<div>` + form("", field+`<input type="hidden" name="who" value="">`) + `</div>`), "", wmap(state, "typed/nm/1/3", `document.querySelector('[name=who]').value`, "ann")},
		{"a scrolled box and an open part", markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="a"`, boxes)), `document.querySelector('.box').scrollLeft = 20; const b = document.querySelectorAll('.box')[1]; b.classList.add('seen'); b.scrollTop = 40; b.scrollLeft = 30; document.querySelectorAll('details')[1].open = true; document.querySelectorAll('details')[2].open = false;`, markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="b"`, `<div>new</div>`+boxes)), "", wmap(`[...document.querySelectorAll('.box')].map((x) => x.scrollTop + '-' + x.scrollLeft).join()`, "0-20,40-30", `[...document.querySelectorAll('details')].map((x) => x.open).join()`, "false,true,false")},
		{"one more scrolled box", markup(`<div>` + boxes + `</div>`), `document.querySelectorAll('.box')[1].scrollTop = 40;`, markup(`<div><section>` + boxes + `</section></div>` + boxes), "", wmap(`[...document.querySelectorAll('.box')].map((x) => x.scrollTop).join()`, "0,0,0,0")},
		{"fields change places", markup(form("", `<p>`+field+`</p><p><input id="two"></p>`)), typed + `document.querySelector('#two').value = 'second';`, markup(form("", `<p><input id="two"></p><p>`+field+`</p>`)), "", wmap(state, "typed/nm/1/3", `document.querySelector('#two').value`, "second")},
		{"a wrapper around every kind of field", markup(form("", allFields)), `document.querySelector('#c').checked = true; document.querySelector('#r2').checked = true; document.querySelector('#t').value = 'long'; document.querySelector('#sel').value = 'blue';`, markup(`<div>` + form("", allFields) + `</div>`), "", wmap(`[document.querySelector('#c').checked, document.querySelector('#r2').checked, document.querySelector('#t').value, document.querySelector('#sel').value].join()`, "true,true,long,blue")},
		{"a row's text stays with the row", markup(people(qty, "ann", "bob")), `document.querySelector('#people input').value = '7';`, markup(people(qty, "bob", "dee")), "", wmap(texts("#people li"), "bob,dee", `[...document.querySelectorAll('#people input')].map((x) => x.value).join()`, ",")},
		{"a row of a long list", markup(people(qty, long[1:]...)), `document.querySelectorAll('#people input')[4].value = '7';`, markup(strings.ReplaceAll(people(qty, long...), "<li>", `<li class="row">`)), "", wmap(`[...document.querySelectorAll('#people input')].filter((x) => x.value).map((x) => x.value + x.closest('.row').textContent).join()`, "7n5", `document.querySelectorAll('#people .row').length`, "601")},
		{"what the page added to a form", markup(form(` data-cui-rpc="/a"`, `<div id="tips"><p>one</p></div>`+clobber)), `document.querySelector('#tips').append(document.querySelector('#tips p').cloneNode(true));`, markup(form(` data-cui-rpc="/b"`, `<div id="tips"><p>one</p></div>`+clobber)), "the page has changed what is inside form#f", nil},
		{"what the page added to a removed part", markup(`<div id="box"><section><p class="tip">one</p></section></div>`), `document.querySelector('#box section').append('mine');`, markup(`<div id="box"></div>`), "the page has changed what the edit removes from div#box", nil},
		{"an open dialog in a form", markup(form(` data-cui-rpc="/a"`, `<dialog id="ask"><p>sure?</p></dialog>`)), `document.querySelector('#ask').showModal();`, markup(form(` data-cui-rpc="/b"`, `<dialog id="ask"><p>sure?</p></dialog>`)), "an open dialog or popover is inside what the edit replaces", nil},
		{"an open popover the edit wraps", markup(`<div id="box"><div id="pop" popover>x</div></div>`), `document.querySelector('#pop').showPopover();`, markup(`<div id="box"><section><div id="pop" popover>x</div></section></div>`), "an open dialog or popover is inside what the edit replaces", nil},
		{"what the page wrote in a form", markup(form(` data-cui-rpc="/a"`, `<p id="tip">one</p>`)), `document.querySelector('#tip').firstChild.data = 'mine';`, markup(form(` data-cui-rpc="/b"`, `<p id="tip">one</p>`)), "the page has changed what is inside form#f", wmap(texts("#tip"), "one")},
		{"one more field that looks the same", markup(`<div id="box"><p><input></p><p><input></p></div>`), `document.querySelector('#box input').value = 'typed';`, markup(`<div id="box"><section><p><input></p><p><input></p><p><input></p></section></div>`), "", wmap(`[...document.querySelectorAll('#box input')].map((x) => x.value).join()`, ",,")},
		{"a select gets another default", markup(pick("", "")), `document.querySelector('#sel').value = 'blue';`, markup(pick(" selected", "<option>pink</option>")), "", wmap(`document.querySelector('#sel').value + document.querySelector('#sel').options.length`, "blue4")},
		{"a select nobody used gets another default", markup(pick("", "")), "", markup(pick(" selected", "")), "", wmap(`document.querySelector('#sel').value`, "green")},
		{"a focused button is wired differently", markup(`<button id="go" data-cui-rpc="/a">Go</button>`), `document.querySelector('#go').focus();`, markup(`<button id="go" data-cui-rpc="/b">Go</button>`), "", wmap(`document.activeElement.id + document.activeElement.getAttribute('data-cui-rpc')`, "go/b")},
	})
}

func runTokenModalSubtest(t *testing.T, form func(string, string) string) {
	var renders atomic.Int64
	token := func(n string) string {
		return fmt.Sprintf(`<input type="hidden" name="%s" value="t%d">`, n, renders.Add(1))
	}
	b := firstBuild()
	b.inModal = func() string { return `<form id="in-quick">` + token("panel") + `<input id="q"></form>` }
	s := newSwapSite(t, b)
	b.raw = func() string { return form("", `<input type="hidden" name="id" value="7">`+token("page")) }
	s.swapTo(b)
	s.do("open", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#q")))
	s.wait(`document.activeElement.id === 'q'`)
	s.js(`document.querySelector('#nm').value = 'page'; document.querySelector('#q').value = 'panel'; undefined`)
	for _, b.greeting = range []string{"one", "two"} {
		s.swapTo(b)
		s.want(`['nm', 'q', 'greeting'].map((id) => { const x = document.getElementById(id); return x.value || x.textContent; }).join()`, "page,panel,"+b.greeting)
	}
	for i, want := range []string{"", "eight", ""} {
		b.raw = fixed(form("", fmt.Sprintf(`<input type="hidden" name="page" value="%d">`, 8+i/2)))
		b.greeting = fmt.Sprint(i)
		if want == "" {
			s.reloadTo(b, "you had typed in nm"+newTarget)
			s.mark()
		} else {
			s.swapTo(b)
		}
		s.want(`document.querySelector('#nm').value`, want)
		s.js(`document.querySelector('#nm').value = 'eight'; undefined`)
	}
}

func TestHotSwapReloadsForTextTypedForAnotherTarget(t *testing.T) {
	const field = `<input id="nm" name="nm"><input type="checkbox" id="c"><select id="s"><option>one</option><option>two</option></select>`
	form := func(attrs, more string) string {
		return `<form id="f"` + attrs + `>` + field + more + `<button name="reset">x</button></form>`
	}
	hidden := func(v string) string { return form("", `<input type="hidden" name="id" value="`+v+`">`) }
	btn := func(id string) string {
		return form("", `<button type="button" data-cui-rpc="/reply" data-param-id="`+id+`">Reply</button>`)
	}
	tags := string(ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags"}))
	for name, builds := range map[string][2]string{
		"a form's action":         {form(` action="/t/7"`, ""), form(` action="/t/8"`, "")},
		"a form's request":        {form(` data-cui-rpc="/t/7"`, ""), form(` data-cui-rpc="/t/8"`, "")},
		"a hidden field":          {hidden("7"), hidden("8")},
		"a wrapped form":          {hidden("7"), `<div>` + hidden("8") + `</div>`},
		"a button's request":      {btn("7"), btn("8")},
		"a field for a component": {form(` action="/t/7"`, tags), form(` action="/t/8"`, tags)},
		"a removed button":        {form("", `<button formaction="/t/7">Go</button>`), form("", "")},
		"a part with one request": {`<div data-cui-rpc="/t">` + field + `<input type="hidden" name="id" value="7"></div>`, `<div data-cui-rpc="/t">` + field + `<input type="hidden" name="id" value="8"></div>`},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(builds[0])
			s := newSwapSite(t, b)
			s.js(`document.querySelector('#nm').value = 'for seven'; document.querySelector('#c').checked = true; document.querySelector('#s').value = 'two'; undefined`)
			b.raw = fixed(builds[1])
			s.reloadTo(b, "you had typed in nm"+newTarget)
			s.want(`[document.querySelector('#nm').value, document.querySelector('#c').checked, document.querySelector('#s').value].join()`, ",false,one")
		})
	}
	for name, tc := range map[string][2]string{
		"a tag":         {tags, `const i = document.querySelector('[data-hui-tag-input-field]'); i.focus(); i.value = 'red'; i.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));`},
		"a rich editor": {`<div contenteditable></div>`, `document.querySelector('#f [contenteditable]').textContent = 'for seven';`},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(form(` action="/t/7"`, tc[0]))
			s := newSwapSite(t, b)
			s.sleep(700)
			s.js(`(() => { ` + tc[1] + ` })()`)
			b.raw = fixed(form(` action="/t/8"`, tc[0]))
			s.reloadTo(b, "the page has changed what is inside form#f, and the edit changes what it sends, or where")
		})
	}
	t.Run("a value of the same name that every render draws", func(t *testing.T) {
		var renders atomic.Int64
		page := func(id string) func() string {
			return func() string {
				return fmt.Sprintf(`<form><input type="hidden" name="id" value="%d"></form>`, renders.Add(1)) + hidden(id)
			}
		}
		b := firstBuild()
		b.raw = page("t7")
		s := newSwapSite(t, b)
		s.js(`document.querySelector('#nm').value = 'for seven'; undefined`)
		b.raw = page("t8")
		s.reloadTo(b, "you had typed in nm"+newTarget)
	})
	t.Run("a field left empty", func(t *testing.T) {
		b := firstBuild()
		b.raw = fixed(form(` action="/t/7"`, ""))
		s := newSwapSite(t, b)
		s.js(`document.querySelector('#nm').focus()`)
		b.raw = fixed(form(` action="/t/8"`, ""))
		s.swapTo(b)
		s.want(`document.activeElement.id`, "nm")
	})
	t.Run("a token that went", func(t *testing.T) {
		var renders atomic.Int64
		b := firstBuild()
		b.raw = func() string {
			return form("", fmt.Sprintf(`<input type="hidden" name="csrf" value="t%d">`, renders.Add(1)))
		}
		s := newSwapSite(t, b)
		s.js(`document.querySelector('#nm').value = 'hello'; undefined`)
		b.raw = fixed(form("", ""))
		s.swapTo(b)
		s.want(`document.querySelector('#nm').value`, "hello")
	})
	t.Run("a token", func(t *testing.T) { runTokenModalSubtest(t, form) })
}

const hearWarnings = `(() => { const warn = console.warn; console.warn = (...a) => { window.__warned = a.join(' '); warn(...a); }; })();`

func TestHotSwapClearsTextOfARecordThatWent(t *testing.T) {
	t.Parallel()
	li := replacer(`<li>% <input name="qty"></li>`)
	options := func(two string) func(string) string {
		return replacer(`<li>% <input name="qty"><select><option>one</option><option>` + two + `</option></select></li>`)
	}
	card := replacer(`<div class="card"><p>%</p><input name="qty"></div>`)
	own := replacer(`<div class="card"><p>x</p><input name="qty-%"></div>`)
	label := func(text string) func(string) string {
		return replacer(`<div class="card"><p>%</p><label>` + text + ` <input name="qty"></label></div>`)
	}
	field := func(text string) func(string) string {
		return func(n string) string {
			return `<div class="field">` + strings.Replace(n, "bob", text, 1) + ` <input name="` + n + `"></div>`
		}
	}
	const values = `[...document.querySelectorAll('#list input')].map((x) => x.value).join()`
	list := func(row func(string) string, names ...string) string {
		return `<div id="list">` + repeated(row, names...) + `</div>`
	}
	for name, tc := range map[string]struct{ first, next, want, warned string }{
		"rows":                     {list(li, "ann", "bob", "cid"), list(li, "ann", "dee", "cid"), "a,,c", saysDropped + "qty"},
		"plain elements":           {list(card, "ann", "bob", "cid"), list(card, "ann", "dee", "cid"), "a,,c", saysDropped + "qty"},
		"fields without a name":    {strings.ReplaceAll(list(li, "ann", "bob", "cid"), ` name="qty"`, ""), strings.ReplaceAll(list(li, "ann", "dee", "cid"), ` name="qty"`, ""), "a,,c", saysDropped + "input"},
		"a row alone":              {list(li, "bob"), list(li, "dee"), "", saysDropped + "qty"},
		"fields named by record":   {list(own, "ann", "bob", "cid"), list(own, "ann", "dee", "cid"), "a,,c", saysDropped + "qty-bob"},
		"rows in one form":         {`<form>` + list(li, "ann", "bob", "cid") + `</form>`, `<form>` + list(li, "ann", "dee", "cid") + `</form>`, "a,,c", saysDropped + "qty"},
		"an option of a row alone": {list(options("two"), "bob"), list(options("deux"), "bob"), "b", ""},
		"a space in a row alone":   {`<div id="list"><li>bob <input name="qty"> </li></div>`, `<div id="list"><li class="k">bob <input name="qty"></li></div>`, "b", ""},
		"a label every record has": {list(label("Qty"), "ann", "bob", "cid"), list(label("Quantity"), "ann", "bob", "cid"), "a,b,c", ""},
		"the label of one field":   {list(field("bob"), "ann", "bob", "cid"), list(field("Bob"), "ann", "bob", "cid"), "a,b,c", ""},
		"records in another order": {list(card, "12", "13"), strings.ReplaceAll(list(card, "13", "12"), "<p>", `<p class="who">`), "3,2", ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(tc.first)
			s := newSwapSite(t, b)
			s.js(hearWarnings + `document.querySelectorAll('#list input').forEach((x) => { const who = x.closest('li, div').textContent.trim(); x.value = who[+(who[0] === '1')]; if (x.name.startsWith('qty-')) x.value = x.name[4]; }); undefined`)
			b.raw = fixed(tc.next)
			s.swapTo(b)
			s.want(values, tc.want)
			s.want(`window.__warned || ''`, tc.warned)
		})
	}
	t.Run("a hidden field that names the record", func(t *testing.T) {
		b := firstBuild()
		row := replacer(`<li>% <input name="qty"><input type="hidden" name="id" value="%"></li>`)
		b.raw = fixed(list(row, "ann", "bob"))
		s := newSwapSite(t, b)
		s.js(`document.querySelectorAll('#list [name="qty"]').forEach((x, i) => { x.value = i + 1; }); undefined`)
		b.raw = fixed(list(row, "ann", "dee"))
		s.swapTo(b)
		s.want(values, "1,ann,,dee")
	})
	t.Run("a hidden field a script set", func(t *testing.T) {
		b := firstBuild()
		row := replacer(`<li>% <input type="hidden" id="h" value="0"></li>`)
		b.raw = fixed(list(row, "bob"))
		s := newSwapSite(t, b)
		s.js(hearWarnings + `document.querySelector('#h').value = '5'; undefined`)
		b.raw = fixed(list(row, "dee"))
		s.swapTo(b)
		s.want(`document.querySelector('#h').value + (window.__warned || '')`, "0")
	})
}

func TestHotSwapEditsBesideWhatChangesOnItsOwn(t *testing.T) {
	t.Parallel()
	const old = `<b id="old">x</b>`
	var ids atomic.Int64
	counted := func() string { return fmt.Sprintf(`<i id="tip-%x">x</i><p id="who">ann</p>`, 0x87+ids.Add(1)) }
	next := func(v string) func(*swapBuild) { return markup(strings.Replace(v, ">x<", ">y<", 1)) }
	headRaw := func(h string, r func() string) func(*swapBuild) { return func(b *swapBuild) { b.head, b.raw = h, r } }
	headOnly := func(h string) func(*swapBuild) { return func(b *swapBuild) { b.head = h } }
	cases := []swapCase{
		{"the page's own part", headRaw(`<header id="top">one</header>`, fixed(`<p id="who">ann</p>`)), `document.querySelector('#who').textContent = 'yan';`, headOnly(`<header id="top">two</header>`), "", wmap(texts("#top, #who"), "two,yan")},
		{"an id counted in hex, beside a part the page changed", headRaw(`<header id="top">one</header>`, counted), `document.querySelector('#who').textContent = 'yan';`, headOnly(`<header id="top">two</header>`), "", wmap(texts("#top, #who"), "two,yan")},
		{"an edit in the header, which the page changed", headOnly(`<header id="top"><i id="who">ann</i><b>x</b></header>`), `document.querySelector('#who').textContent = 'yan';`, headOnly(`<header id="top"><i id="who">ann</i><b>y</b></header>`), "the page has changed i#who", nil},
		{"a node a script put in the body", headOnly(`<header id="top">one</header>`), `document.body.append(Object.assign(document.createElement('p'), { textContent: 'mine', id: 'mine' }));`, headOnly(`<header id="top">two</header>`), "", wmap(texts("#top, #mine"), "two,mine")},
		{"words a script added in a dialog", markup(`<dialog id="dlg"><b id="old">x</b></dialog>`), `document.querySelector('#dlg').append('yan');`, next(`<dialog id="dlg"><b id="old">x</b></dialog>`), "the page has changed dialog#dlg", nil},
		{"a part a script changed and took out", markup(`<p id="who">ann</p>` + old), `const x = document.querySelector('#who'); x.textContent = 'yan'; x.remove();`, next(`<p id="who">ann</p>` + old), "", wmap(texts("#who, #old"), "y")},
		{"records in another order on the server", func(b *swapBuild) {
			b.raw = afterTheLoad(`<div><p>ann</p><p>bob</p></div>`+old, `<div><p>bob</p><p>ann</p></div>`+old)
		}, "", next(`<div><p>bob</p><p>ann</p></div>` + old), "two renders of the last build differ in", nil},
		{"the header", headRaw(`<header id="top">one</header>`, fixed(old)), `document.querySelector('#top').textContent = 'mine';`, next(old), "", wmap(texts("#top, #old"), "mine,y")},
		{"a part a script moved into a dialog", markup(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), `document.querySelector('#dlg').append(document.querySelector('#mv')); document.querySelector('#dlg').showModal();`, next(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), "", wmap(texts("#dlg #mv, #old"), "ann,y")},
		{"words that a filter marked", markup(`<p id="mk">Reactivity</p>` + old), `document.querySelector('#mk').innerHTML = 'Re<mark>act</mark>ivity';`, next(`<p id="mk">Reactivity</p>` + old), "", wmap(`document.querySelector('#mk').innerHTML`, "Re<mark>act</mark>ivity", texts("#old"), "y")},
		{"other words with a mark", markup(`<p id="mk">ann</p>` + old), `document.querySelector('#mk').innerHTML = '<mark>yan</mark>';`, next(`<p id="mk">ann</p>` + old), "the page has changed p#mk", nil},
		{"an edit to words that a filter marked", markup(`<p id="mk">Reactivity</p>`), `document.querySelector('#mk').innerHTML = 'Re<mark>act</mark>ivity';`, markup(`<p id="mk">Signals</p>`), "the page has changed the text the edit touches", wmap(texts("#mk"), "Signals")},
		{"a part a script moved elsewhere", markup(`<div id="slot"><p id="mv">ann</p></div><div id="to"></div>` + old), `document.querySelector('#to').append(document.querySelector('#mv'));`, next(`<div id="slot"><p id="mv">ann</p></div><div id="to"></div>` + old), "the page has changed div#slot", nil},
		{"a changed part in a dialog", markup(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), `document.querySelector('#mv').firstChild.data = 'yan'; document.querySelector('#dlg').append(document.querySelector('#mv'));`, next(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), "the page has changed p#mv", nil},
		{"a picture in place of another", markup(`<div id="pic"><source src="/ann.png"></div>` + old), `document.querySelector('#pic').innerHTML = '<source src="/yan.png">';`, next(`<div id="pic"><source src="/ann.png"></div>` + old), "the page has changed div#pic", nil},
		{"a picture in place of a space", markup(`<p id="pic"> </p>` + old), `document.querySelector('#pic').innerHTML = '<svg></svg>';`, next(`<p id="pic"> </p>` + old), "", wmap(texts("#old"), "y")},
		{"words the page shows already", markup(`<p id="tip">one</p>` + old), `document.querySelector('#tip').firstChild.data = 'two';`, next(`<p id="tip">two</p>` + old), "", wmap(texts("#tip, #old"), "two,y")},
	}
	for _, v := range []string{`<dialog>mine</dialog>`, `<p popover>mine</p>`, `<p data-cui-widget="own">mine</p>`} {
		cases = append(cases, swapCase{"added " + v, markup(`<div id="part"></div>` + old), `document.querySelector('#part').innerHTML = ` + fmt.Sprintf("%q", v), next(`<div id="part"></div>` + old), "", wmap(texts("#part, #old"), "mine,y")})
	}
	for _, attrs := range []string{`data-cui-outlet="x"`, `data-cui-area="x"`, `data-cui-widget="own"`, `data-island="x"`, `data-cui-poll="60s" data-cui-poll-src="/feed"`, `data-cui-live="x"`, `data-cui-live-field="x"`, `data-cui-signal="x"`, `role="status"`, `role="alert"`, `role="log"`, `role="timer"`, `aria-live="polite"`, `data-cui-comp="cui-sheet-pill"`, `data-hui-resizable-size`} {
		v := `<div id="part" ` + attrs + `>ann</div>` + old
		cases = append(cases, swapCase{attrs, markup(v), `document.querySelector('#part').textContent = 'yan';`, next(v), "", wmap(texts("#part, #old"), "yan,y")})
	}
	v := `<div id="part" data-cui-signal="x" data-cui-signal-mode="attr" data-cui-signal-attr="title" title="ann">ann</div>` + old
	cases = append(cases,
		swapCase{"an attribute a signal writes", markup(v), `window.__gofastr.setSignal('x', 'mine');`, next(v), "", wmap(`document.querySelector('#part').title`, "mine", texts("#old"), "y")},
		swapCase{"a removed part with an attribute a signal writes", markup(`<div id="box">` + v + `</div>`), `window.__gofastr.setSignal('x', 'mine'); document.querySelector('#part').textContent = 'yan';`, markup(`<div id="box"></div>`), "the page has changed what the edit removes from div#box", nil},
		swapCase{"the text beside an attribute a signal writes", markup(v), `document.querySelector('#part').textContent = 'yan';`, next(v), "the page has changed div#part", nil},
	)
	for _, el := range []string{`<a href="7">`, `<source src="7">`, `<img alt="7">`, `<i title="7">`, `<form action="7">`, `<form method="get">`, `<button formaction="7">`, `<button formmethod="get">`, `<i data-cui-rpc="7">`, `<i data-cui-rpc="/x" data-cui-rpc-method="7">`, `<i data-cui-rpc="/x" data-cui-rpc-body="7">`, `<i data-param-id="7">`, `<i id="7">`, `<i class="7">`, `<i aria-expanded="7">`, `<i data-state="7">`} {
		w, attr := `<div id="part">`+el+`</div>`+old, el[strings.LastIndex(el, " ")+1:strings.LastIndex(el, "=")]
		rel := "the page has changed "
		if attr == "class" || attr == "aria-expanded" || attr == "data-state" {
			rel = ""
		}
		cases = append(cases, swapCase{el, markup(w), `document.querySelector('#part').firstChild.setAttribute('` + attr + `', 'post');`, next(w), rel, nil})
	}
	for attrs, rel := range map[string]string{`class="%"`: "", `style="top: %px"`: "", `nonce="%"`: "", `aria-current="%"`: "", `data-cui-live-tag="%"`: "", `data-id="%"`: "two renders of the last build differ in div#part", `aria-label="%"`: "two renders of the last build differ in div#part"} {
		w := `<div id="part" ` + attrs + `>ann</div>` + old
		cases = append(cases, swapCase{"a second render with another " + attrs, func(b *swapBuild) {
			b.raw = afterTheLoad(strings.ReplaceAll(w, "%", "1"), strings.ReplaceAll(w, "%", "2"))
		}, "", next(strings.ReplaceAll(w, "%", "2")), rel, nil})
	}
	for name, tmpl := range map[string]string{"a clock": `<p id="at">%</p>`, "an address with the time": `<a id="at" href="/f?t=%">f</a>`} {
		var second atomic.Int64
		clock := func(rest string) func() string {
			return func() string {
				second.CompareAndSwap(0, time.Now().UnixMilli())
				return strings.Replace(tmpl, "%", fmt.Sprint((time.Now().UnixMilli()-second.Load()+999)/1000), 1) + rest
			}
		}
		cases = append(cases, swapCase{name, func(b *swapBuild) { b.raw = clock(old) }, "", func(b *swapBuild) { b.raw = clock(`<b id="old">y</b>`) }, "", wmap(texts("#old"), "y")})
	}
	runSwapCases(t, cases)
}

func TestHotSwapSaysWhichTextItDropped(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw = fixed(`<p><input name="old-field"><input type="hidden" name="set"></p>`)
	s := newSwapSite(t, b)
	s.js(hearWarnings + `document.querySelector('[name=old-field]').value = 'typed'; document.querySelector('[name=set]').value = 'by the page'; undefined`)
	b.raw = fixed(`<p>no field</p>`)
	s.swapTo(b)
	s.wait(`window.__warned`)
	s.want(`window.__warned`, saysDropped+"old-field")
}

func policy(drawn string) func(*swapBuild) {
	return func(b *swapBuild) {
		b.head = `<meta http-equiv="Content-Security-Policy" content="img-src 'self' 'nonce-` + drawn + `'">`
		b.header = http.Header{"Content-Security-Policy": {"style-src 'self' 'unsafe-inline'; img-src 'self' 'nonce-" + drawn + "' 'sha256-" + drawn + "'"}}
	}
}

func TestHotSwapMarkup(t *testing.T) {
	t.Parallel()
	const tops = `['#styled', '#more'].map((q) => getComputedStyle(document.querySelector(q)).top).join()`
	var tick atomic.Int64
	each := func(format string) func(*swapBuild) {
		return func(b *swapBuild) {
			b.raw = func() string {
				return strings.ReplaceAll(format, "%", fmt.Sprintf("%d%c", tick.Add(1), 'a'+rune(tick.Load()%26)))
			}
		}
	}
	letters := func(format string) func(*swapBuild) {
		return func(b *swapBuild) {
			b.raw = func() string { return strings.ReplaceAll(format, "%", string('a'+rune(tick.Add(1)%26))) }
		}
	}
	hdr := func(k, v string) func(*swapBuild) { return func(b *swapBuild) { b.header = http.Header{k: {v}} } }
	nop := func(*swapBuild) {}
	runSwapCases(t, []swapCase{
		{"a style attribute the CSP refuses on load", func(b *swapBuild) {
			b.header, b.raw = http.Header{"Content-Security-Policy": {"style-src-attr 'none'"}}, fixed(`<div id="box"><p id="styled">x</p></div>`)
		}, "", markup(`<div id="box"><p id="styled" style="top: 1px">x</p><p id="more" style="top: 1px">y</p></div>`), "", wmap(tops, "auto,auto", `document.querySelector('#more').getAttribute('style')`, "top: 1px")},
		{"a style attribute", markup(`<div id="box"><p id="styled">x</p></div>`), "", markup(`<div id="box"><p id="styled" style="top: 1px">x</p><p id="more" style="top: 1px">y</p></div>`), "", wmap(tops, "1px,1px")},
		{"an attribute every render changes", each(`<time id="at" datetime="%">today</time>`), "", each(`<time id="at" datetime="%">today</time>`), "", wmap(`parseInt(document.querySelector('#at').getAttribute('datetime')) > 1`, "true")},
		{"words every render changes", each(`<p id="tip">tip-%a</p>`), "", markup(`<p id="tip">another tip</p>`), "", wmap(texts("#tip"), "another tip")},
		{"a form token every render changes", each(`<input type="hidden" id="token" value="%">`), "", markup(`<input type="hidden" id="token" value="new">`), "", wmap(`document.querySelector('#token').value`, "new")},
		{"a hidden input the page set", markup(`<input type="hidden" id="token" value="1">`), `document.querySelector('#token').value = 'mine';`, markup(`<input type="hidden" id="token" value="2">`), "the page has changed value on input#token since it loaded", wmap(`document.querySelector('#token').value`, "2")},
		{"an attribute the page changed", markup(`<p id="tip" title="one">x</p>`), `document.querySelector('#tip').title = 'mine';`, markup(`<p id="tip" title="two">x</p>`), "the page has changed title on p#tip since it loaded", wmap(`document.querySelector('#tip').title`, "two")},
		{"an attribute the edit removes", markup(`<p id="tip" title="one">x</p>`), "", markup(`<p id="tip">x</p>`), "", wmap(`document.querySelector('#tip').hasAttribute('title')`, "false")},
		{"a class that reads like a counted id", each(`<p id="field-%">x</p><p id="size" class="field-small">y</p>`), "", each(`<p id="field-%">x</p><p id="size" class="field-large">y</p>`), "", wmap(`document.querySelector('#size').className`, "field-large")},
		{"a class that reads like an id counted in letters", letters(`<p id="field-%">x</p><p id="size" class="field-small">y</p>`), "", letters(`<p id="field-%">x</p><p id="size" class="field-large">y</p>`), "", wmap(`document.querySelector('#size').className`, "field-large")},
		{"an event handler in a polled region", markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed"><p id="tip" onclick="a()">x</p></div>`), "", markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed"><p id="tip" onclick="b()">x</p></div>`), "onclick on p#tip changed", nil},
		{"an event handler attribute", markup(`<p id="tip" onclick="a()">x</p>`), "", markup(`<p id="tip" onclick="b()">x</p>`), "onclick on p#tip changed", nil},
		{"a shadow root", markup(`<div id="box"></div>`), "", markup(`<div id="box"><div id="host"><template shadowrootmode="open"><b>in</b></template></div></div>`), "a shadow root in the page changed", wmap(`document.querySelector('#host').shadowRoot.textContent`, "in")},
		{"a template", markup(`<template id="tpl"><b>one</b></template>`), "", markup(`<template id="tpl"><b>two</b></template>`), "", wmap(`document.querySelector('#tpl').content.textContent`, "two")},
		{"a style block in the body", markup(`<style>#tip { color: red }</style>`), "", markup(`<style>#tip { color: blue }</style>`), "a <style> in the page body changed", nil},
		{"a style block new to the body", markup(`<div id="box"></div>`), "", markup(`<div id="box"><section><style>#tip { color: blue }</style></section></div>`), "a <style> in the page body changed", nil},
		{"a stricter policy", nop, "", hdr("Content-Security-Policy", "img-src 'none'"), "the page's security headers changed", nil},
		{"what a frame shows", markup(`<iframe title="x" srcdoc="one"></iframe>`), "", markup(`<iframe title="x" srcdoc="two"></iframe>`), "srcdoc on iframe changed", nil},
		{"another permissions policy", nop, "", hdr("Permissions-Policy", "camera=(self)"), "the page's security headers changed", nil},
		{"another opener policy", nop, "", hdr("Cross-Origin-Opener-Policy", "unsafe-none"), "the page's security headers changed", nil},
		{"another embedder policy", nop, "", hdr("Cross-Origin-Embedder-Policy", "credentialless"), "the page's security headers changed", nil},
		{"another referrer policy", nop, "", hdr("Referrer-Policy", "no-referrer"), "the page's security headers changed", nil},
		{"a policy with a nonce and a hash", policy("a"), "", policy("b"), "", wmap(`[...document.querySelectorAll('meta[http-equiv]')].map((m) => m.content).join()`, "img-src 'self' 'nonce-a'")},
		{"a policy in the head", func(b *swapBuild) { b.head = `<meta http-equiv="Content-Security-Policy" content="img-src *">` }, "", func(b *swapBuild) { b.head = `<meta http-equiv="Content-Security-Policy" content="img-src 'none'">` }, "the page's security headers changed", nil},
		{"a style block in the head", func(b *swapBuild) { b.head = `<style>#tip { color: red }</style>` }, "", func(b *swapBuild) { b.head = `<style>#tip { color: blue }</style>` }, "a <style> in the head changed", nil},
		{"a script turns into a module", markup(`<script src="/extra.js?m"></script>`), "", markup(`<script src="/extra.js?m" type="module"></script>`), "the page's scripts changed", nil},
		{"another script", nop, "", markup(`<script src="/extra.js?more"></script>`), "the page's scripts changed", nil},
		{"a title and the head's facts",
			func(b *swapBuild) {
				b.head = `<meta name="x-note" content="one"><meta name="x-gone" content="1"><link rel="canonical" href="/one">`
			}, "",
			func(b *swapBuild) {
				b.title, b.head = "Start", `<meta name="x-note" content="two"><meta name="x-new" content="1"><link rel="canonical" href="/two">`
			}, "",
			wmap(`document.title.startsWith('Start')`, "true", `['x-note', 'x-gone', 'x-new'].map((n) => document.querySelector('meta[name=' + n + ']')?.content).join()`, "two,,1", `[...document.querySelectorAll('link[rel=canonical]')].map((l) => l.getAttribute('href')).join()`, "/two")},
	})
}

func TestHotSwapGivesNewMarkupItsOwnIDs(t *testing.T) {
	t.Parallel()
	refs := false
	process := func(labels ...string) func() string {
		var n atomic.Int64
		withRefs := refs
		return func() string {
			var out strings.Builder
			out.WriteString(`<div id="blocks">`)
			for _, l := range labels {
				i := int(n.Add(1))
				fmt.Fprintf(&out, `<section><h2 id="block-%d">%s</h2><pre aria-labelledby="block-%d">code</pre>`, i, l, i)
				if withRefs {
					fmt.Fprintf(&out, `<a href="#block-%d">up</a>`, i)
				}
				out.WriteString(`</section>`)
			}
			out.WriteString(`</div>`)
			return out.String()
		}
	}
	const named = `[...document.querySelectorAll('#blocks pre')].map((x) => document.getElementById(x.getAttribute('aria-labelledby')).textContent).join()`
	const unique = `new Set([...document.querySelectorAll('[id]')].map((x) => x.id)).size === document.querySelectorAll('[id]').length`
	b := firstBuild()
	b.raw = process("one", "two")
	s := newSwapSite(t, b)
	s.js(`window.__first = document.querySelector('#blocks section')`)
	b.raw = process("zero", "one", "two")
	s.swapTo(b)
	s.want(named, "zero,one,two")
	s.want(unique, "true")
	b.raw = process("zero", "half", "one", "two!")
	s.swapTo(b)
	s.want(named, "zero,half,one,two!")
	s.want(unique, "true")
	s.want(`window.__first === document.querySelectorAll('#blocks section')[2]`, "true")

	refs = true
	b.raw = process("zero", "half", "one", "two?")
	s.swapTo(b)
	s.want(`[...document.querySelectorAll('#blocks a')].map((x) => document.querySelector(x.getAttribute('href')).textContent).join()`, "zero,half,one,two?")
	s.want(`window.__first === document.querySelectorAll('#blocks section')[2]`, "true")

	var n atomic.Int64
	for _, id := range []string{"intro", "block-%d"} {
		blocks := process("zero", "half", "one", "two?")
		b.raw = func() string {
			return blocks() + fmt.Sprintf(`<h5 id="%s">x</h5>`, strings.Replace(id, "%d", fmt.Sprint(100+n.Add(1)), 1))
		}
		s.swapTo(b)
	}
	s.want(`/^block-\d+$/.test(document.querySelector('h5').id)`, "true")
}

func TestHotSwapSignals(t *testing.T) {
	t.Parallel()
	page := func(seed, body string) func(*swapBuild) {
		return markup(`<script type="application/json" id="gofastr-signals">{"n":` + seed + `}</script><div id="box">` + body + `</div>`)
	}
	shown := func(n string) string { return `<b data-cui-signal="n">` + n + `</b>` }
	attr := func(n string) string {
		return `<i id="at" data-cui-signal="n" data-cui-signal-mode="attr" data-cui-signal-attr="title" title="` + n + `">x</i>`
	}
	const set = `window.__gofastr.setSignal('n', 5);`
	runSwapCases(t, []swapCase{
		{"the seed changes", page("1", shown("1")+attr("1")), set, page("2", shown("2")+attr("2")), "", wmap(`window.__gofastr.getSignal('n') + '/' + document.querySelector('#box b').textContent + '/' + document.querySelector('#at').title`, "2/2/2")},
		{"an element that shows it is new", page("1", shown("1")), set, page("1", shown("1")+`<i data-cui-signal="n">1</i>`), "", wmap(texts("#box [data-cui-signal]"), "5,5", `window.__gofastr.getSignal('n')`, "5")},
		{"an element that shows it is replaced", page("1", `<div data-cui-rpc="/a">`+shown("1")+`</div>`), set, page("1", `<div data-cui-rpc="/b">`+shown("1")+`</div>`), "", wmap(texts(`#box [data-cui-rpc="/b"]`), "5")},
		{"a row that shows it", page("1", `<ul><li>`+shown("1")+`<i id="x">x</i></li></ul>`), set, page("1", `<ul><li>`+shown("1")+`<i id="x" title="t">x</i></li></ul>`), "", wmap(texts("#box b")+` + document.querySelector('#x').title`, "5t")},
	})
}

func TestHotSwapWidgets(t *testing.T) {
	t.Run("an open one set up differently", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		s.openQuick()
		b.stuck = true
		s.reloadTo(b, "the open quick widget is set up differently")
	})
	t.Run("a panel shown from the start", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		s.js(`document.body.append(document.createElement('div'))`)
		b.panel = "one"
		s.swapTo(b)
		s.wait(`document.querySelector('#side-note')?.checkVisibility()`)
		b.panel = "two"
		s.swapTo(b)
		s.want(texts("#side-note"), "two")
		s.js(`window.__gofastr.closeWidget('side')`)
		s.wait(`!document.querySelector('#side-note')?.checkVisibility()`)
		b.greeting = "edited"
		s.swapTo(b)
		s.sleep(300)
		s.want(`!!document.querySelector('#side-note')?.checkVisibility()`, "false")
	})
	t.Run("a closed one that left the page", func(t *testing.T) {
		b := firstBuild()
		b.extra, b.panel, b.shut = true, "one", true
		s := newSwapSite(t, b)
		const known = `Object.keys(window.__gofastr._widgetCatalog).sort().join()`
		s.wait(known + ` === 'quick,second,side'`)
		s.js(`(() => { const G = window.__gofastr, get = G.fetch || window.fetch; G.fetch = (url, init) => (String(url).includes('/__gofastr/widgets') ? (G.fetch = get, Promise.resolve(new Response('', { status: 500 }))) : get(url, init)); })()`)
		b.elsewhere = true
		s.swapTo(b)
		s.want(known, "quick,second,side")
		b.greeting = "edited"
		s.swapTo(b)
		s.want(known, "quick,side")
		s.js(`window.__gofastr.openWidget('second')`)
		s.want(`!!document.querySelector('#second-title')`, "false")
	})
	t.Run("an open one with nothing to compare", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		s.js(`window.addEventListener('fui:widget-open', () => { window.__gofastr._chromeCache = {}; }, true)`)
		s.openQuick()
		b.greeting = "edited"
		s.reloadTo(b, "the open quick widget has nothing to compare with")
	})
	t.Run("the first panel of a page", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		s.openOther(false)
		s.mark()
		s.want(`!!window.__gofastr._mountByName`, "false")
		b.panel = "one"
		s.swapTo(b)
		s.wait(`window.__gofastr._widgets.side?.root.checkVisibility()`)
	})
	for reason, next := range map[string]func(*swapBuild){
		"the open side widget is set up differently": func(b *swapBuild) { b.panel = "" },
		"the open side widget left the page":         func(b *swapBuild) { b.shut = true },
	} {
		t.Run(reason, func(t *testing.T) {
			b := firstBuild()
			b.panel = "one"
			s := newSwapSite(t, b)
			s.wait(`window.__gofastr._widgets.side`)
			next(&b)
			s.reloadTo(b, reason)
			s.want(`!!document.querySelector('#side-note')?.checkVisibility()`, "false")
		})
	}
}

func TestHotSwapChangesAnIDAfterOneLikeItWent(t *testing.T) {
	t.Parallel()
	feed := func(id, inner string) string {
		return `<i id="` + id + `">x</i><div data-cui-poll="60s" data-cui-poll-src="/feed">` + inner + `</div>`
	}
	var renders atomic.Int64
	b := firstBuild()
	b.raw = func() string {
		if n := renders.Add(1); n > 1 {
			return feed("row-1", fmt.Sprintf("visit %d", n))
		}
		return feed("row-1", `<b id="row-2">y</b>`)
	}
	s := newSwapSite(t, b)
	for _, id := range []string{"row-5", "row-6"} {
		b.raw = fixed(feed(id, ""))
		s.swapTo(b)
		s.want(`document.querySelector('i[id^=row]').id`, id)
	}
}

func TestHotSwapWithTextInManyRows(t *testing.T) {
	t.Parallel()
	table := func(class string) string {
		var out strings.Builder
		for _, side := range []string{"a", "b"} {
			fmt.Fprintf(&out, `<div class="%s"><ul>`, class)
			for row := range 60 {
				fmt.Fprintf(&out, `<li><input name="qty">`)
				for col := range 20 {
					fmt.Fprintf(&out, `<b>%s%d.%d</b>`, side, row, col)
				}
				fmt.Fprint(&out, `</li>`)
			}
			fmt.Fprint(&out, `</ul></div>`)
		}
		return out.String()
	}
	b := firstBuild()
	b.raw = fixed(table("one"))
	s := newSwapSite(t, b)
	s.js(`document.querySelectorAll('li [name="qty"]').forEach((x) => { x.value = '7'; }); undefined`)
	b.raw = fixed(table("two"))
	s.swapTo(b)
	s.want(`[...document.querySelectorAll('.two li [name="qty"]')].filter((x) => x.value === '7').length`, "120")
}

func measureTableSwap(t *testing.T, rows int) int {
	t.Helper()
	b := firstBuild()
	b.raw = fixed(longTable("a", rows))
	s := newSwapSite(t, b)
	s.js(`(() => { const info = console.info; window.__took = []; console.info = (...a) => { const ms = / in, (\d+) ms$/.exec(a[0]); if (ms) window.__took.push(+ms[1]); info(...a); }; })()`)
	for _, class := range []string{"b", "c", "d"} {
		b.raw = fixed(longTable(class, rows))
		s.swapTo(b)
	}
	s.wait(`window.__took.length === 3`)
	ms, err := strconv.Atoi(s.eval(`Math.min(...window.__took)`))
	req(t, err == nil, "%v", err)
	return ms
}

func TestHotSwapIsQuickInATableOfAnyLength(t *testing.T) {
	t.Parallel()
	a, b := measureTableSwap(t, 490), measureTableSwap(t, 2000)
	t.Logf("490 rows took %d ms, 2000 rows %d ms", a, b)
	chk(t, a <= 4*b && b <= 4*a, "490=%d ms 2000=%d ms", a, b)
}

func TestHotSwapEditsTheRecordARegionWasRefilledWith(t *testing.T) {
	t.Parallel()
	const link = `<a href="/delete/ann">Delete</a>`
	for name, tc := range map[string]struct{ part, click string }{
		"a click": {`<div id="part" data-cui-signal="who" data-cui-signal-mode="html"><h2>ann</h2>%</div><button id="go" data-cui-rpc="/who" data-cui-rpc-signal="who">Next</button>`, "#go"},
		"a poll":  {`<div id="part" data-cui-poll="5s" data-cui-poll-src="/who"><h2>ann</h2>%</div>`, ""},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.mount = func(rt *router.Router) {
				h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, `<h2>yan</h2>`) })
				rt.Get("/who", h)
				rt.Post("/who", h)
			}
			b.raw = fixed(strings.ReplaceAll(tc.part, "%", ""))
			s := newSwapSite(t, b)
			if tc.click != "" {
				s.do("click", chromedp.Click(chromedp.CSS(tc.click)))
			}
			s.wait(`document.querySelector('#part').textContent === 'yan'`)
			b.raw = fixed(strings.ReplaceAll(tc.part, "%", link))
			s.serve(b.handler(t))
			s.wait(`document.querySelector('#part a')`)
			s.want(`document.querySelector('#part').innerHTML`, `<h2>ann</h2>`+link)
		})
	}
}

func TestHotSwapEditsOneOfTwoRegions(t *testing.T) {
	t.Parallel()
	const signals = `<h2 id="who" data-cui-signal="who">ann</h2><div id="acts" data-cui-signal="acts" data-cui-signal-mode="html"><button>Follow</button>%</div>`
	const islands = `<div id="who" data-island="who"><h2>ann</h2></div><div id="acts" data-island="acts"><button>Follow</button>%</div>`
	const polls = `<div id="who" data-cui-poll="60s" data-cui-poll-src="/who"><h2>ann</h2></div><div id="acts" data-cui-poll="60s" data-cui-poll-src="/acts"><button>Follow</button>%</div>`
	const again, who = `document.querySelector('#acts').innerHTML = '<button>Follow</button>';`, `document.querySelector('#who h2').textContent = 'yan';`
	was := func(v string) func(*swapBuild) { return markup(strings.Replace(v, "%", "", 1)) }
	next := func(v string) func(*swapBuild) {
		return markup(strings.Replace(v, "%", `<a href="/delete/ann">Delete</a>`, 1))
	}
	reloaded := wmap(texts("#who, #acts a"), "ann,Delete")
	keptYan := wmap(texts("#who, #acts a"), "yan,Delete")
	imgIslands := strings.Replace(islands, "<h2>ann</h2>", `<img alt="ann" src="data:,">`, 1)
	plainActs := strings.Replace(islands, ` data-island="acts"`, "", 1)
	runSwapCases(t, []swapCase{
		{"two signals", was(signals), `window.__gofastr.setSignal('who', 'yan'); window.__gofastr.setSignal('acts', '<button>Follow</button>');`, next(signals), "the page has changed h2#who", reloaded},
		{"two islands", was(islands), who + again, next(islands), "the page has changed div#who", reloaded},
		{"two islands, one known by its picture", was(imgIslands), `document.querySelector('#who img').alt = 'yan';` + again, next(imgIslands), "the page has changed div#who", nil},
		{"two polled regions", was(polls), who + again, next(polls), "the page has changed div#who", reloaded},
		{"a polled region that looks different too", was(polls), who + `document.querySelector('#acts').innerHTML = '<button>Unfollow</button>';`, next(polls), "the page has changed div#who", reloaded},
		{"a plain part that a script drew again", was(plainActs), who + again, next(plainActs), "the page has changed div#who", reloaded},
		{"only the edited one drawn again", was(islands), again, next(islands), "", reloaded},
		{"only the other one drawn again", was(islands), who, next(islands), "", keptYan},
		{"the other one shows the new build already", was(islands), who + `document.querySelector('#acts').innerHTML = '<button>Follow</button><a href="/delete/ann">Delete</a>';`, next(islands), "", keptYan},
		{"a region outside main", func(b *swapBuild) {
			b.head = `<header><div id="who" data-island="who"><h2>ann</h2></div></header>`
			was(`<div id="acts" data-island="acts"><button>Follow</button>%</div>`)(b)
		}, who + again, next(`<div id="acts" data-island="acts"><button>Follow</button>%</div>`), "", keptYan},
	})
	t.Run("two real polls", func(t *testing.T) {
		b := firstBuild()
		b.mount = func(rt *router.Router) {
			for path, body := range map[string]string{"/who": `<h2>yan</h2>`, "/acts": `<button>Follow</button>`} {
				rt.Get(path, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, body) }))
			}
		}
		live := strings.ReplaceAll(polls, "60s", "5s")
		was(live)(&b)
		s := newSwapSite(t, b)
		s.js(`window.__was = document.querySelector('#acts button')`)
		s.wait(`document.querySelector('#who').textContent === 'yan' && !window.__was.isConnected`)
		next(live)(&b)
		s.reloadTo(b, "the page has changed div#who")
	})
}

func TestHotSwapNamesARegionAServerActionFilled(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw = fixed(`<div id="found" data-cui-signal="found" data-cui-signal-mode="html"></div><button id="find" data-cui-rpc="/find" data-cui-rpc-method="POST" data-cui-rpc-signal="found">Find</button>`)
	b.mount = func(rt *router.Router) {
		rt.Post("/find", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<p id="hit">hit</p>`)
		}))
	}
	s := newSwapSite(t, b)
	s.do("find", chromedp.Evaluate[chromedp.Void](`(() => { const info = console.info; console.info = (...a) => { (window.__said ||= []).push(a.join(' ')); info(...a); }; })()`), chromedp.Click(chromedp.CSS("#find")), chromedp.WaitVisible(chromedp.CSS("#hit")))
	b.greeting = "edited"
	s.swapTo(b)
	s.wait(`window.__said?.length === 2`)
	s.want(`window.__said[0].startsWith('[gofastr] swapped the new build in, ')`, "true")
	s.want(`window.__said[1]`, "[gofastr] still from the last build, until the server sends it again: div#found")
	s.want(texts("#hit"), "hit")
}

// --- Stylesheets & static assets ---

func sheetFiles(head string, files map[string]string) func(*swapBuild) {
	return func(b *swapBuild) { b.head, b.files = head, files }
}

func missing(build string) func(*router.Router) {
	return func(rt *router.Router) {
		rt.Get("/pic.svg", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, build, http.StatusNotFound) }))
	}
}

func drawing(class string) func(*router.Router) {
	return func(rt *router.Router) {
		rt.Get("/pic.svg", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			http.ServeContent(w, r, "pic.svg", time.Unix(1, 0), strings.NewReader(`<svg xmlns="http://www.w3.org/2000/svg" class="`+class+`"/>`))
		}))
	}
}

func top(id string) string { return `getComputedStyle(document.querySelector('` + id + `')).marginTop` }

func TestHotSwapDoesNotTakeANewFileForTheOldOne(t *testing.T) {
	t.Parallel()
	late := func(s *swapSite, el string) {
		s.js(`(() => { const G = window.__gofastr, get = G.fetch || window.fetch; G.fetch = (url, init) => (/\/(pic|late)\./.test(url) && !window.__send ? new Promise((done) => { window.__send = () => done(get(url, init)); }) : get(url, init)); document.body.insertAdjacentHTML('beforeend', '` + el + `'); })()`)
		s.wait(`window.__send`)
	}
	send := func(s *swapSite) { s.sleep(400); s.js(`window.__send()`) }
	t.Run("an image", func(t *testing.T) {
		b := firstBuild()
		b.mount = drawing("a")
		s := newSwapSite(t, b)
		late(s, `<img alt="" src="/pic.svg">`)
		b.mount = drawing("b")
		s.serve(b.handler(t))
		send(s)
		s.wait(`document.readyState === 'complete' && !window.__kept`)
		s.want(`window.__gofastrLiveReload.reason`, "/pic.svg may have changed")
	})
	t.Run("a stylesheet", func(t *testing.T) {
		sheet := func(px string) func(*router.Router) {
			return func(rt *router.Router) {
				rt.Get("/late.css", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "text/css")
					_, _ = fmt.Fprint(w, `#greeting { margin-top: `+px+` }`)
				}))
			}
		}
		b := firstBuild()
		b.mount = sheet("1px")
		s := newSwapSite(t, b)
		late(s, `<link rel="stylesheet" href="/late.css">`)
		b.mount = sheet("2px")
		s.serve(b.handler(t))
		send(s)
		s.wait(top("#greeting") + ` === '2px'`)
		s.want(`window.__kept`, "true")
	})
	t.Run("an image the page has from the new build", func(t *testing.T) {
		b := firstBuild()
		b.mount = drawing("a")
		s := newSwapSite(t, b)
		s.js(`(() => { const G = window.__gofastr, get = G.fetch || window.fetch; G.fetch = async (url, init) => { if (new URL(url, location.href).pathname !== location.pathname || window.__asked) return get(url, init); window.__asked = true; document.body.insertAdjacentHTML('beforeend', '<img alt="" src="/pic.svg">'); while (!performance.getEntriesByName(location.origin + '/pic.svg').length) await new Promise((done) => setTimeout(done, 20)); await new Promise((done) => setTimeout(done, 100)); return get(url, init); }; })()`)
		b.greeting = "edited"
		s.swapTo(b)
		s.want(`window.__asked`, "true")
	})
}

func TestHotSwapSheets(t *testing.T) {
	t.Parallel()
	const site, greeting, clock = `<link rel="stylesheet" href="/site.css?v=3">`, "#greeting", "#clock"
	const twice = `<link rel="stylesheet" href="/site.css"><link rel="stylesheet" href="/site.css" media="screen">`
	rule := func(sel, px string) string { return sel + ` { margin-top: ` + px + ` }` }
	links := func(attr string) string {
		return `[...document.querySelectorAll('link[href*="/site.css"]')].map((l) => l.getAttribute('` + attr + `')).join()`
	}
	var drawn atomic.Int64
	var cases []swapCase
	for name, m := range map[string]string{
		"a preloaded image": `<link rel="preload" as="image" href="/pic.svg"><p>x</p>`,
		"a drawing by part": `<svg width="10" height="10"><use href="/pic.svg#i"></use></svg>`,
		"a poster":          `<video poster="/pic.svg"></video>`,
		"an object":         `<object data="/pic.svg"></object>`,
		"an image button":   `<form><input type="image" alt="Go" src="/pic.svg"></form>`,
	} {
		cases = append(cases, swapCase{name, func(b *swapBuild) { b.raw, b.mount = fixed(m), drawing("a") }, "", func(b *swapBuild) { b.mount = drawing("b") }, "/pic.svg changed", nil})
	}
	runSwapCases(t, append(cases, []swapCase{
		{"an image drawn for each request", func(b *swapBuild) {
			b.raw = fixed(`<img id="pic" alt="" src="/chart.svg">`)
			b.mount = func(rt *router.Router) {
				rt.Get("/chart.svg", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Content-Type", "image/svg+xml")
					_, _ = fmt.Fprintf(w, `<svg xmlns="http://www.w3.org/2000/svg" id="n%d"/>`, drawn.Add(1))
				}))
			}
		}, "", func(b *swapBuild) { b.greeting = "edited" }, "", wmap(greetText, "edited")},
		{"an image that is missing in both", func(b *swapBuild) { b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), missing("one") }, "", func(b *swapBuild) { b.greeting, b.mount = "new", missing("two") }, "", nil},
		{"an image of the same size and time", func(b *swapBuild) { b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), drawing("ab") }, "", func(b *swapBuild) { b.mount = drawing("ba") }, "/pic.svg changed", nil},
		{"a file whose address says a version by hand", sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), "", sheetFiles(site, map[string]string{"/site.css": rule(greeting, "2px")}), "", wmap(top(greeting), "2px", `document.querySelectorAll('link[href*="/site.css"]').length`, "1")},
		{"a file another one imports", sheetFiles(site, map[string]string{"/site.css": `@import "/in.css";`, "/in.css": rule(greeting, "1px")}), "", sheetFiles(site, map[string]string{"/site.css": `@import "/in.css";`, "/in.css": rule(greeting, "2px")}), "/in.css changed", wmap(top(greeting), "2px")},
		{"two addresses of one path", sheetFiles(`<link rel="stylesheet" href="/part.css?a"><link rel="stylesheet" href="/part.css?b">`, map[string]string{"/part.css": ""}), "", sheetFiles(`<link rel="stylesheet" href="/part.css?a"><link rel="stylesheet" href="/part.css?c">`, map[string]string{"/part.css": ""}), "", wmap(`[...document.querySelectorAll('link[href*="/part.css"]')].map((l) => l.getAttribute('href')).join()`, "/part.css?a,/part.css?c")},
		{"one file linked twice", sheetFiles(twice, map[string]string{"/site.css": rule(greeting, "1px")}), "", sheetFiles(twice, map[string]string{"/site.css": rule(greeting, "2px")}), "", wmap(`[...document.styleSheets].filter((s) => s.href?.includes('/site.css')).map((s) => s.cssRules[0].style.marginTop).join()`, "2px,2px", links("media"), ",screen")},
		{"an attribute of a link", sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), "", sheetFiles(`<link rel="stylesheet" href="/site.css?v=3" media="print">`, map[string]string{"/site.css": rule(greeting, "1px")}), "", wmap(links("media"), "print", top(greeting)+` === `+top("#open-none, "+greeting), "true")},
		{"a link the page turned off", sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), `document.querySelector('link[href*="/site.css"]').disabled = true;`, sheetFiles(site, map[string]string{"/site.css": rule(greeting, "7px")}), "", wmap(top(greeting)+` !== '7px'`, "true", `document.querySelector('link[href*="/site.css"]').disabled`, "true")},
		{"an alternate stylesheet", sheetFiles(`<link rel="alternate stylesheet" title="Dark" href="/site.css">`, map[string]string{"/site.css": rule(greeting, "1px")}), "", sheetFiles(`<link rel="alternate stylesheet" title="Dark" href="/site.css">`, map[string]string{"/site.css": rule(greeting, "7px")}), "", wmap(top(greeting)+` !== '7px'`, "true", links("rel")+` + `+links("title"), "alternate stylesheetDark")},
		{"a stylesheet the page turned off", sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), `document.querySelector('link[href*="/site.css"]').sheet.disabled = true;`, sheetFiles(site, map[string]string{"/site.css": rule(greeting, "7px")}), "", wmap(top(greeting)+` !== '7px'`, "true")},
		{"app.css without its link", func(*swapBuild) {}, `document.querySelector('#cui-app-css').remove();`, func(b *swapBuild) { b.primary = "#b00020" }, "app.css changed and the page has no link to it", nil},
		{"another file linked", sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), "", sheetFiles(site+`<link rel="stylesheet" href="/more.css">`, map[string]string{"/site.css": rule(greeting, "1px"), "/more.css": rule(clock, "2px")}), "the page links other stylesheets", wmap(top(clock), "2px")},
		{"a link the page removed", sheetFiles(site, map[string]string{"/site.css": rule(greeting, "1px")}), `document.querySelector('link[href*="/site.css"]').remove();`, sheetFiles(`<link rel="stylesheet" href="/site.css?v=4">`, map[string]string{"/site.css": rule(greeting, "2px")}), "the page has changed its stylesheet links", wmap(top(greeting), "2px")},
		{"a script whose address says a version by hand", sheetFiles(`<script defer src="/more.js?v=3"></script>`, map[string]string{"/more.js": "window.__more = 1;"}), "", sheetFiles(`<script defer src="/more.js?v=3"></script>`, map[string]string{"/more.js": "window.__more = 2;"}), "/more.js changed", wmap(`window.__more`, "2")},
		{"an image", func(b *swapBuild) {
			b.raw, b.files = fixed(`<img id="pic" alt="" src="/pic.svg">`), map[string]string{"/pic.svg": `<svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"/>`}
		}, "", func(b *swapBuild) {
			b.files = map[string]string{"/pic.svg": `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="10"/>`}
		}, "/pic.svg changed", wmap(`document.querySelector('#pic').naturalWidth`, "20")},
	}...))
}

func TestHotSwapEditsOneSheetTwice(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	file := func(px string) { b.files = map[string]string{"/site.css": `#greeting { margin-top: ` + px + ` }`} }
	b.head = `<link rel="stylesheet" href="/site.css">`
	file("1px")
	s := newSwapSite(t, b)
	for _, px := range []string{"2px", "3px"} {
		file(px)
		s.swapTo(b)
		s.want(top("#greeting"), px)
		s.want(`document.querySelectorAll('link[href*="/site.css"]').length`, "1")
	}
	const href = `document.querySelector('link[href*="/site.css"]').getAttribute('href')`
	s.want(href+`.split('dev=').length`, "2")
	was := s.eval(href)
	s.swapTo(b)
	s.want(href, was)
	b.head = `<link rel="stylesheet" href="/site.css?v=2">`
	file("4px")
	s.swapTo(b)
	s.want(top("#greeting"), "4px")
	next := b.handler(t)
	var asked atomic.Int32
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/site.css" && r.URL.RawQuery != "v=2" {
			asked.Add(1)
		}
		next.ServeHTTP(w, r)
	}))
	build := s.eval(`window.__gofastrLiveReload.build`)
	s.wait(`window.__gofastrLiveReload.ready && window.__gofastrLiveReload.build !== '` + build + `'`)
	chk(t, asked.Load() == 0, "old href read %d times", asked.Load())
}

func TestHotSwapWithAScriptFromElsewhere(t *testing.T) {
	t.Parallel()
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = fmt.Fprint(w, `window.__away = 1;`)
	}))
	t.Cleanup(away.Close)
	b := firstBuild()
	b.head = `<script defer src="` + away.URL + `/x.js"></script>`
	s := newSwapSite(t, b)
	s.wait(`window.__away`)
	b.greeting = "edited"
	s.swapTo(b)
	s.want(greetText, "edited")
}

func runStylesNewMarkupCase(t *testing.T, fails bool) {
	b := firstBuild()
	s := newSwapSite(t, b)
	s.js(`new MutationObserver(() => { const card = document.querySelector('[data-cui-comp="ui-card"]'); if (card) window.__first ??= getComputedStyle(card).borderTopStyle; }).observe(document.body, { childList: true, subtree: true })`)
	b.card = "Card"
	next := b.handler(t)
	var asked atomic.Bool
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/__gofastr/comp/ui-card.css" && !asked.Swap(true) {
			time.Sleep(200 * time.Millisecond)
			if fails {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
		}
		next.ServeHTTP(w, r)
	}))
	if fails {
		s.wait(`document.readyState === 'complete' && !window.__kept`)
		s.want(`window.__gofastrLiveReload.reason`, "a stylesheet of the new build did not load")
		return
	}
	s.wait(`window.__first`)
	s.want(`window.__first + window.__kept`, "solidtrue")
}

func TestHotSwapStylesNewMarkupFirst(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("the sheet fails %v", fails), func(t *testing.T) { runStylesNewMarkupCase(t, fails) })
	}
}

func TestHotSwapDoesNotWaitForASheet(t *testing.T) {
	t.Parallel()
	for name, refuse := range map[string]func(http.ResponseWriter, *http.Request){
		"refused":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"never answers": func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() },
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			if name == "never answers" {
				b.patience = "300"
			}
			s := newSwapSite(t, b)
			b.primary = "#b00020"
			next := b.handler(t)
			var asked atomic.Bool
			start := time.Now()
			s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/__gofastr/app.css" && !asked.Swap(true) {
					refuse(w, r)
					return
				}
				next.ServeHTTP(w, r)
			}))
			s.wait(`document.readyState === 'complete' && !window.__kept`)
			chk(t, time.Since(start) <= 6*time.Second, "reload took %v", time.Since(start))
			s.want(`window.__gofastrLiveReload.reason`, "a stylesheet of the new build did not load")
		})
	}
}

const manifest = "/__gofastr/manifest.js"

func serveEdited(w http.ResponseWriter, r *http.Request, next http.Handler, oldNew ...string) {
	rec := httptest.NewRecorder()
	next.ServeHTTP(rec, r)
	rec.Header().Del("Content-Length")
	maps.Copy(w.Header(), rec.Header())
	_, _ = fmt.Fprint(w, strings.NewReplacer(oldNew...).Replace(rec.Body.String()))
}

func TestHotSwapReplacesOneComponentsSheet(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("open", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
	s.wait(quickPad + ` === '11px'`)
	was := s.eval(`window.__gofastr_catalog['swap-panel'].version`)
	next := b.handler(t)
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/__gofastr/comp/swap-panel.css" && r.URL.Query().Get("v") == "edited":
			w.Header().Set("Content-Type", "text/css")
			_, _ = fmt.Fprint(w, `[data-cui-comp="swap-panel"] { padding-left: 55px }`)
		case r.URL.Path == "/" || r.URL.Path == manifest:
			serveEdited(w, r, next, manifest+"?", manifest+"?edited&amp;", was, "edited")
		default:
			next.ServeHTTP(w, r)
		}
	}))
	s.wait(quickPad + ` === '55px'`)
	s.want(`window.__kept + '/' + document.querySelectorAll('[data-cui-style="swap-panel"]').length`, "true/1")
}

func TestHotSwapGivesTheSheetsBackWhenTheReloadIsRefused(t *testing.T) {
	b := firstBuild()
	b.head, b.files, b.raw = `<link rel="stylesheet" href="/site.css">`, map[string]string{"/site.css": `#greeting { margin-top: 1px }`}, fixed(`<p id="said">one</p>`)
	s := newSwapSite(t, b)
	s.openOther(false)
	s.mark()
	asked := make(chan struct{}, 4)
	err := chromedp.Listen(s.ctx, func(ev any) {
		if _, ok := ev.(*page.EventJavascriptDialogOpening); ok {
			go func() {
				_ = chromedp.Do(s.ctx, chromedptest.Send(page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{}))
				asked <- struct{}{}
			}()
		}
	})
	req(t, err == nil, "%v", err)
	s.do("hold", chromedp.Click(chromedp.CSS("#note")), chromedp.Evaluate[chromedp.Void](`(() => { window.__hold = (e) => e.preventDefault(); window.addEventListener('beforeunload', window.__hold); document.querySelector('#greeting').firstChild.data = 'mine'; })()`))
	const sheets = `JSON.stringify([...document.querySelectorAll('link[rel~=stylesheet]')].map((l) => [l.id, l.getAttribute('href'), l.dataset.cuiStyle, l.dataset.cuiBundle])) + JSON.stringify(window.__gofastr_catalog) + [...window.__gofastr._sheetLinks || []].length + [...window.__gofastr._pendingLinks].sort()`
	was := s.eval(sheets)
	first := b
	b.greeting, b.primary, b.pad = "edited", "#b00024", "33px"
	s.serve(b.handler(t))
	waitCh(t, asked, "the page never asked to leave")
	s.want(`window.__kept`, "true")
	chk(t, s.eval(sheets) == was, "sheets changed")
	s.js(`window.removeEventListener('beforeunload', window.__hold); document.querySelector('#greeting').firstChild.data = 'hello'`)
	first.greeting, first.primary, first.pad = "third", "#b00023", "44px"
	s.swapTo(first)
	s.want(greetText+` + `+panelPad, "third44px")
}
