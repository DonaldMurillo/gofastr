package dev_test

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// swapCase is one edit: a page rendered by one build, what happens in the tab,
// and the build that follows.
type swapCase struct {
	name   string
	first  func(*swapBuild)
	script string // run in the page before the next build
	next   func(*swapBuild)
	reload string // the reason of a full reload, empty for a swap
	want   map[string]string
}

// sameWidgets refuses a build with widgets of its own: every build in the
// process mounts them in one registry, and the cases run side by side.
func sameWidgets(t *testing.T, b swapBuild) swapBuild {
	t.Helper()
	first := firstBuild()
	if b.panel != "" || b.extra || b.stuck || b.inModal != nil || b.modal != first.modal || b.pad != first.pad {
		t.Fatal("a case that runs beside others changes the widgets; give it a t.Run of its own")
	}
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
				s.do("change the page", chromedp.Evaluate[chromedp.Void](`(() => { `+tc.script+` })()`))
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
				if got := s.eval(expr); got != want {
					t.Errorf("%s = %q, want %q", expr, got, want)
				}
			}
		})
	}
}

func markup(v string) func(*swapBuild) { return func(b *swapBuild) { b.raw = fixed(v) } }

func texts(sel string) string {
	return `[...document.querySelectorAll('` + sel + `')].map((e) => e.textContent).join()`
}

func people(row func(string) string, names ...string) string {
	out := `<ul id="people">`
	for _, n := range names {
		out += `<li>` + row(n) + `</li>`
	}
	return out + `</ul>`
}

func name(n string) string { return `<span>` + n + `</span>` }

func note(word string) func(string) string {
	return func(n string) string { return name(n) + `<b>` + word + ` ` + n + `</b>` }
}

func withLink(n string) string { return name(n) + `<a href="/delete/` + n + `">Delete</a>` }

// An edit goes to the node the server rendered it for, or the tab reloads.
func TestHotSwapEditsTheRightRow(t *testing.T) {
	t.Parallel()
	const links = `[...document.querySelectorAll('#people li')].map((x) => x.textContent + x.querySelector('a').getAttribute('href')).join()`
	const both = "annDelete/delete/ann,bobDelete/delete/bob"
	redraw := func(markup string) string {
		return `document.querySelector('#people').innerHTML = ` + fmt.Sprintf("%q", markup) + `;`
	}
	const kept = `window.__node = document.querySelector('.keep');`
	runSwapCases(t, []swapCase{
		{
			name:   "an element with an id, after another like it",
			first:  markup(`<p class="keep" id="keep">one</p>`),
			script: kept,
			next:   markup(`<p class="keep" id="new">one</p><p id="keep">two</p>`),
			want:   map[string]string{`window.__node === document.querySelector('#keep')`: "true"},
		},
		{
			name:   "a form with the same fields, after another",
			first:  markup(`<form class="keep"><input name="q"></form>`),
			script: kept,
			next:   markup(`<form class="keep"><input name="nick"></form><form class="wide"><input name="q"></form>`),
			want:   map[string]string{`window.__node === document.querySelector('form.wide')`: "true"},
		},
		{
			name:   "a paged list gets a link in each row",
			first:  markup(people(name, "ann", "bob")),
			script: redraw(`<li><span>yan</span></li><li><span>zoe</span></li>`),
			next:   markup(people(withLink, "ann", "bob")),
			reload: "the page has changed",
			want:   map[string]string{links: both},
		},
		{
			name:   "rows the page rewrote in place get a link",
			first:  markup(people(name, "ann", "bob")),
			script: `document.querySelectorAll('#people span').forEach((x, i) => { x.firstChild.data = ['yan', 'zoe'][i]; });`,
			next:   markup(people(withLink, "ann", "bob")),
			reload: "the page has changed span",
			want:   map[string]string{links: both},
		},
		{
			name:   "rows the page rewrote in place get an attribute",
			first:  markup(people(func(n string) string { return name(n) + `<a>Delete</a>` }, "ann", "bob")),
			script: `document.querySelectorAll('#people span').forEach((x, i) => { x.firstChild.data = ['yan', 'zoe'][i]; });`,
			next:   markup(people(withLink, "ann", "bob")),
			reload: "the page has changed span",
			want:   map[string]string{links: both},
		},
		{
			name:   "rows that changed on the server right after the load",
			first:  func(b *swapBuild) { b.raw = afterTheLoad(people(name, "12"), people(name, "13")) },
			next:   markup(people(withLink, "13")),
			reload: "two renders of the last build differ in",
			want:   map[string]string{links: "13Delete/delete/13"},
		},
		{
			name:   "other words in a row the page rewrote in place",
			first:  markup(people(note("old"), "ann", "bob")),
			script: `document.querySelector('#people span').firstChild.data = 'yan';`,
			next:   markup(people(note("new"), "ann", "bob")),
			reload: "the page has changed span",
			want:   map[string]string{texts("#people li"): "annnew ann,bobnew bob"},
		},
		{
			name:   "words the page rewrote in place",
			first:  markup(`<p id="tip">one</p>`),
			script: `document.querySelector('#tip').firstChild.data = 'mine';`,
			next:   markup(`<p id="tip">two</p>`),
			reload: "the page has changed the text the edit touches",
			want:   map[string]string{texts("#tip"): "two"},
		},
		{
			name:   "a list that already shows the new row",
			first:  markup(people(name, "ann", "bob")),
			script: redraw(`<li><span>ann</span></li><li><span>bob</span></li><li><span>cid</span></li>`),
			next:   markup(people(name, "ann", "bob", "cid")),
			want:   map[string]string{texts("#people li"): "ann,bob,cid"},
		},
		{
			name:   "a list that already shows the new row, an edit beside it",
			first:  markup(people(name, "ann", "bob") + `<b id="old">x</b>`),
			script: redraw(`<li><span>ann</span></li><li><span>bob</span></li><li><span>cid</span></li>`),
			next:   markup(people(name, "ann", "bob", "cid") + `<b id="old">y</b>`),
			want:   map[string]string{texts("#people li, #old"): "ann,bob,cid,y"},
		},
		{
			name:   "a list the page drew again unchanged, an edit beside it",
			first:  markup(people(name, "ann", "bob") + `<b id="old">x</b>`),
			script: redraw(`<li><span>ann</span></li><li><span>bob</span></li>`),
			next:   markup(people(name, "ann", "bob") + `<b id="old">y</b>`),
			want:   map[string]string{texts("#people li, #old"): "ann,bob,y"},
		},
		{
			name:   "a list the page drew again unchanged",
			first:  markup(people(name, "ann", "bob")),
			script: redraw(`<li><span>ann</span></li><li><span>bob</span></li>`),
			next:   markup(people(withLink, "ann", "bob", "cid")),
			want:   map[string]string{links: both + ",cidDelete/delete/cid"},
		},
		{
			name:   "a row removed from a list the user sorted",
			first:  markup(people(name, "ann", "bob", "cid")),
			script: `const l = document.querySelector('#people'); l.prepend(l.lastElementChild);`,
			next:   markup(people(name, "ann", "bob")),
			reload: "the page has changed ul#people",
			want:   map[string]string{texts("#people li"): "ann,bob"},
		},
		{
			name:   "a row added to a list the page added to",
			first:  markup(people(name, "ann")),
			script: `const l = document.querySelector('#people'), x = l.firstChild.cloneNode(true); x.textContent = 'mine'; l.append(x);`,
			next:   markup(people(name, "ann", "bob")),
			reload: "the page has changed ul#people",
			want:   map[string]string{texts("#people li"): "ann,bob"},
		},
		{
			name:   "an edit to every row of a list the page added to",
			first:  markup(people(name, "ann", "bob")),
			script: `const l = document.querySelector('#people'); l.append(l.firstChild.cloneNode(true));`,
			next:   markup(people(withLink, "ann", "bob")),
			reload: "the page has changed ul#people",
			want:   map[string]string{links: both},
		},
		{
			name:   "a removed part the page had sorted",
			first:  markup(`<div id="box">` + people(name, "ann", "bob") + `</div>`),
			script: `const l = document.querySelector('#people'); l.prepend(l.lastElementChild);`,
			next:   markup(`<div id="box"></div>`),
			reload: "the page has changed what the edit removes from div#box",
		},
		{
			name:   "a polled list that polled since",
			first:  markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed">` + people(name, "ann", "bob") + `</div>`),
			script: redraw(`<li><span>ann</span></li><li><span>bob</span></li><li><span>cid</span></li>`),
			next:   markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed">` + people(name, "ann", "bob", "dee") + `</div>`),
			want:   map[string]string{texts("#people li"): "ann,bob,dee"},
		},
		{
			name:   "a part the page removed",
			first:  markup(`<div id="box"><p id="gone">x</p></div>`),
			script: `document.querySelector('#gone').remove();`,
			next:   markup(`<div id="box"><p id="gone">y</p></div>`),
			reload: "the page has changed what the edit touches",
			want:   map[string]string{texts("#gone"): "y"},
		},
		{
			name:   "a part the page removed, an edit elsewhere",
			first:  markup(`<div id="box"><p id="gone">x</p><b>one</b></div>`),
			script: `document.querySelector('#gone').remove();`,
			next:   markup(`<div id="box"><p id="gone">x</p><b>two</b></div>`),
			want:   map[string]string{texts("#box"): "two"},
		},
		{
			name:  "a long table",
			first: markup(longTable("a", 600)),
			next:  markup(longTable("b", 610)),
			want:  map[string]string{`document.querySelectorAll('#long .b').length + '/' + document.querySelector('#long tr:last-child').textContent`: "610/cell 609"},
		},
	})
}

// afterTheLoad renders one thing for the visit and another from then on.
// What an edit says is about the record the part around it shows. When the
// page shows another one there, or two renders of one build do, it reloads.
func TestHotSwapEditsTheRecordItWasRenderedFor(t *testing.T) {
	t.Parallel()
	card := func(more string) func(string) string {
		return func(n string) string {
			return `<div class="card"><h2>` + n + `</h2>` + strings.ReplaceAll(more, "%", n) + `</div>`
		}
	}
	each := func(row func(string) string, names ...string) string {
		out := ""
		for _, n := range names {
			out += row(n)
		}
		return out
	}
	const link, plain = `<a href="/delete/%">Delete</a>`, `<b>x</b>`
	const cards = `[...document.querySelectorAll('.card')].map((x) => x.querySelector('h2').textContent + (x.querySelector('[href]')?.getAttribute('href') || '')).join()`
	rename := `document.querySelectorAll('.card h2').forEach((x, i) => { x.firstChild.data = ['yan', 'zoe'][i]; });`
	in := func(attrs, inner string) string { return `<div id="part" ` + attrs + `>` + inner + `</div>` }
	refill := func(inner string) string {
		return `document.querySelector('#part').innerHTML = ` + fmt.Sprintf("%q", inner) + `;`
	}
	cases := []swapCase{
		{name: "records that are plain elements get a link", first: markup(each(card(plain), "ann", "bob")), script: rename, next: markup(each(card(plain+link), "ann", "bob")),
			reload: "the page has changed h2", want: map[string]string{cards: "ann/delete/ann,bob/delete/bob"}},
		{name: "records that are plain elements get an address", first: markup(each(card(`<a>Delete</a>`), "ann", "bob")), script: rename, next: markup(each(card(link), "ann", "bob")),
			reload: "the page has changed h2", want: map[string]string{cards: "ann/delete/ann,bob/delete/bob"}},
		{name: "records that are plain elements get a request", first: markup(each(card(`<button>x</button>`), "ann", "bob")), script: rename, next: markup(each(card(`<button data-cui-rpc="/delete/%">x</button>`), "ann", "bob")),
			reload: "the page has changed h2"},
		{name: "a record alone in the page", first: markup(`<h2 id="who">ann</h2><p id="does"></p>`), script: `document.querySelector('#who').textContent = 'yan';`, next: markup(`<h2 id="who">ann</h2><p id="does"><a href="/delete/ann">Delete</a></p>`),
			reload: "the page has changed h2#who", want: map[string]string{`document.querySelector('#who').textContent`: "ann"}},
		{name: "a menu in a row", first: markup(`<table><tr><td class="who">ann</td><td><ul><li>Open</li></ul></td></tr></table>`), script: `document.querySelector('.who').firstChild.data = 'yan';`, next: markup(`<table><tr><td class="who">ann</td><td><ul><li>Open<a href="/delete/ann">Delete</a></li></ul></td></tr></table>`),
			reload: "the page has changed td"},
		{name: "an address the page changed", first: markup(`<p><a id="go" href="/t/7">Open</a><b>x</b></p>`), script: `document.querySelector('#go').setAttribute('href', '/t/8');`, next: markup(`<p><a id="go" href="/t/7">Open</a><b>x</b><a href="/delete/7">Delete</a></p>`),
			reload: "the page has changed a#go"},
		{name: "a record that changed on the server right after the load", first: func(b *swapBuild) { b.raw = afterTheLoad(card(plain)("12"), card(plain)("13")) }, next: markup(card(plain + link)("13")),
			reload: "two renders of the last build differ in h2", want: map[string]string{cards: "13/delete/13"}},
		{name: "a record that came right after the load", first: func(b *swapBuild) { b.raw = afterTheLoad(each(card(plain), "ann"), each(card(plain), "ann", "bob")) }, next: markup(each(card(plain+link), "ann", "bob")),
			reload: "two renders of the last build differ in"},
		{name: "a record that went right after the load", first: func(b *swapBuild) { b.raw = afterTheLoad(each(card(plain), "ann", "bob"), each(card(plain), "ann")) }, next: markup(each(card(plain+link), "ann")),
			reload: "two renders of the last build differ in"},
		{name: "an address that changed right after the load", first: func(b *swapBuild) {
			b.raw = afterTheLoad(`<p><a href="/t/7">Open</a></p>`, `<p><a href="/t/8">Open</a></p>`)
		}, next: markup(`<p><a href="/t/8">Open</a><a href="/delete/8">Delete</a></p>`),
			reload: "two renders of the last build differ in a"},
		{name: "a text the page put in place of another", first: markup(`<p id="who">ann</p><p id="does"></p>`), script: `document.querySelector('#who').textContent = 'yan';`, next: markup(`<p id="who">ann</p><p id="does"><a href="/delete/ann">Delete</a></p>`),
			reload: "the page has changed p#who"},
		{name: "a part the page filled with other tags", first: markup(in("", `<h2>ann</h2>`)), script: refill(`<h3>yan</h3>`), next: markup(in("", `<h2>ann</h2><a href="/delete/ann">Delete</a>`)),
			reload: "the page has changed div#part"},
		{name: "a button that names another record", first: markup(card(`<button>Follow</button>`)("ann")), script: `document.querySelector('.card button').textContent = 'Following';`, next: markup(card(`<button>Follow</button>` + link)("ann")),
			reload: "the page has changed button"},
		{name: "a readout that says something else now", first: markup(card(`<output>1</output>`)("ann")), script: `document.querySelector('.card output').textContent = '2';`, next: markup(card(`<output>1</output>` + link)("ann")),
			want: map[string]string{cards: "ann/delete/ann", texts(".card output"): "2"}},
		{name: "an edit inside a readout that says something else now", first: markup(card(`<output>1</output>`)("ann")), script: `document.querySelector('.card output').textContent = '2';`, next: markup(card(`<output>1<i>%</i></output>`)("ann")),
			reload: "the page has changed output"},
		{name: "a region that polled, an edit beside it", first: markup(in(`data-cui-poll="60s" data-cui-poll-src="/feed"`, `<p>ann</p>`) + plain), script: refill(`<p>yan</p>`), next: markup(in(`data-cui-poll="60s" data-cui-poll-src="/feed"`, `<p>ann</p>`) + plain + `<i id="new">new</i>`),
			want: map[string]string{texts("#part, #new"): "yan,new"}},
		{name: "a region that polled, in a card that names another record", first: markup(card(in(`data-cui-poll="60s" data-cui-poll-src="/feed"`, `<p>one</p>`))("ann")), script: `document.querySelector('.card h2').firstChild.data = 'yan'; ` + refill(`<p>two</p>`), next: markup(card(in(`data-cui-poll="60s" data-cui-poll-src="/feed"`, `<p>one</p>`+link))("ann")),
			reload: "the page has changed h2"},
		{name: "other words in a region that polled, in a card that names another record", first: markup(card(in(`data-cui-poll="60s" data-cui-poll-src="/feed"`, `<p>one</p>`))("ann")), script: `document.querySelector('.card h2').firstChild.data = 'yan'; ` + refill(`<p>two</p>`), next: markup(card(in(`data-cui-poll="60s" data-cui-poll-src="/feed"`, `<p>three</p>`))("ann")),
			reload: "the page has changed h2"},
		{name: "something added to an empty element", first: markup(in("", "") + plain), script: refill(`<svg></svg>`), next: markup(in("", "") + plain + `<i id="new">new</i>`),
			want: map[string]string{texts("#new"): "new", `!!document.querySelector('#part svg')`: "true"}},
	}
	cases = append(cases, swapCase{name: "a server action's part that shows another record", first: markup(in(`data-cui-signal="who" data-cui-signal-mode="html"`, `<h2>ann</h2>`)), script: `window.__gofastr.setSignal('who', '<h2>yan</h2>');`, next: markup(in(`data-cui-signal="who" data-cui-signal-mode="html"`, `<h2>ann</h2><a href="/delete/ann">Delete</a>`)),
		reload: "the page has changed div#part", want: map[string]string{texts("#part"): "annDelete"}})
	for kind, attrs := range map[string]string{
		"an island":       `data-island="who"`,
		"a pushed island": `data-island="who" data-cui-push`,
		"a plain part":    ``,
	} {
		cases = append(cases, swapCase{name: kind + " that shows another record", first: markup(in(attrs, `<h2>ann</h2>`)), script: refill(`<h2>yan</h2>`), next: markup(in(attrs, `<h2>ann</h2><a href="/delete/ann">Delete</a>`)),
			reload: "the page has changed div#part", want: map[string]string{texts("#part"): "annDelete"}})
	}
	runSwapCases(t, cases)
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
	out := `<table id="long"><tbody>`
	for i := range rows {
		out += fmt.Sprintf(`<tr><td class="%s">cell %d</td></tr>`, class, i)
	}
	return out + `</tbody></table>`
}

func TestHotSwapKeepsWhatWasTyped(t *testing.T) {
	t.Parallel()
	const typed = `const n = document.querySelector('#nm'); n.focus(); n.value = 'typed'; n.setSelectionRange(1, 3);`
	const state = `(() => { const n = document.querySelector('#nm'); return [n.value, document.activeElement.id, n.selectionStart, n.selectionEnd].join('/'); })()`
	kept := map[string]string{state: "typed/nm/1/3"}
	field := `<label>Name <input id="nm" name="nm"></label>`
	form := func(attrs, inner string) string { return `<form id="f"` + attrs + `>` + inner + `</form>` }
	pick := func(chosen, more string) string {
		return `<select id="sel"><option>red</option><option` + chosen + `>green</option><option>blue</option>` + more + `</select>`
	}
	var long []string
	for i := range 601 {
		long = append(long, fmt.Sprintf("n%d", i))
	}
	qty := func(n string) string { return name(n) + `<input name="qty">` }
	const box = `<div class="box" style="height: 20px; width: 20px; overflow: auto"><p style="height: 200px; width: 200px">tall and wide</p></div>`
	const clobber = `<input name="id"><input name="children"><input name="attributes"><input name="className"><button name="reset">x</button>`
	const boxes = box + box + `<details><summary>a</summary>x</details><details><summary>b</summary>x</details><details open><summary>c</summary>x</details>`
	runSwapCases(t, []swapCase{
		{name: "a form gets a wrapper", first: markup(form("", field)), script: typed, next: markup(`<div class="box">` + form("", field) + `</div>`), want: kept},
		{name: "a form is wired differently", first: markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="a"`, field)), script: typed + `window.__form = document.querySelector('#f');`, next: markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="b"`, field)),
			want: map[string]string{state: "typed/nm/1/3", `window.__form.isConnected`: "false", `document.querySelector('#f').getAttribute('data-cui-rpc-signal')`: "b"}},
		{name: "a form whose fields are named as properties", first: markup(form("", field+clobber)), script: typed, next: markup(`<div>` + form(` class="wide"`, field+clobber) + `</div>`), want: kept},
		{name: "a form gets one more button", first: markup(form(` action="/a"`, field+`<button>Save</button>`)), script: typed, next: markup(form(` action="/a"`, field+`<button>Save</button><button formaction="/b">Send</button><input type="hidden" name="more" value="1">`)), want: kept},
		{name: "a hidden field the page set", first: markup(form("", field+`<input type="hidden" name="who" value="">`)), script: typed + `document.querySelector('[name=who]').value = 'ann';`, next: markup(`<div>` + form("", field+`<input type="hidden" name="who" value="">`) + `</div>`),
			want: map[string]string{state: "typed/nm/1/3", `document.querySelector('[name=who]').value`: "ann"}},
		{name: "a scrolled box and an open part", first: markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="a"`, boxes)), script: `document.querySelector('.box').scrollLeft = 20; const b = document.querySelectorAll('.box')[1]; b.classList.add('seen'); b.scrollTop = 40; b.scrollLeft = 30; document.querySelectorAll('details')[1].open = true; document.querySelectorAll('details')[2].open = false;`,
			next: markup(form(` data-cui-rpc="/a" data-cui-rpc-signal="b"`, `<div>new</div>`+boxes)),
			want: map[string]string{`[...document.querySelectorAll('.box')].map((x) => x.scrollTop + '-' + x.scrollLeft).join()`: "0-20,40-30", `[...document.querySelectorAll('details')].map((x) => x.open).join()`: "false,true,false"}},
		{name: "one more scrolled box", first: markup(`<div>` + boxes + `</div>`), script: `document.querySelectorAll('.box')[1].scrollTop = 40;`, next: markup(`<div><section>` + boxes + `</section></div>` + boxes),
			want: map[string]string{`[...document.querySelectorAll('.box')].map((x) => x.scrollTop).join()`: "0,0,0,0"}},
		{name: "fields change places", first: markup(form("", `<p>`+field+`</p><p><input id="two"></p>`)), script: typed + `document.querySelector('#two').value = 'second';`, next: markup(form("", `<p><input id="two"></p><p>`+field+`</p>`)),
			want: map[string]string{state: "typed/nm/1/3", `document.querySelector('#two').value`: "second"}},
		{name: "a wrapper around every kind of field", first: markup(form("", `<input type="checkbox" id="c"><input type="radio" name="r" id="r1" checked><input type="radio" name="r" id="r2"><textarea id="t"></textarea>`+pick("", ""))),
			script: `document.querySelector('#c').checked = true; document.querySelector('#r2').checked = true; document.querySelector('#t').value = 'long'; document.querySelector('#sel').value = 'blue';`,
			next:   markup(`<div>` + form("", `<input type="checkbox" id="c"><input type="radio" name="r" id="r1" checked><input type="radio" name="r" id="r2"><textarea id="t"></textarea>`+pick("", "")) + `</div>`),
			want:   map[string]string{`[document.querySelector('#c').checked, document.querySelector('#r2').checked, document.querySelector('#t').value, document.querySelector('#sel').value].join()`: "true,true,long,blue"}},
		{name: "a row's text stays with the row", first: markup(people(qty, "ann", "bob")), script: `document.querySelector('#people input').value = '7';`, next: markup(people(qty, "bob", "dee")),
			want: map[string]string{texts("#people li"): "bob,dee", `[...document.querySelectorAll('#people input')].map((x) => x.value).join()`: ","}},
		{name: "a row of a long list", first: markup(people(qty, long[1:]...)), script: `document.querySelectorAll('#people input')[4].value = '7';`, next: markup(strings.ReplaceAll(people(qty, long...), "<li>", `<li class="row">`)),
			want: map[string]string{`[...document.querySelectorAll('#people input')].filter((x) => x.value).map((x) => x.value + x.closest('.row').textContent).join()`: "7n5", `document.querySelectorAll('#people .row').length`: "601"}},
		{name: "what the page added to a form", first: markup(form(` data-cui-rpc="/a"`, `<div id="tips"><p>one</p></div>`+clobber)), script: `document.querySelector('#tips').append(document.querySelector('#tips p').cloneNode(true));`, next: markup(form(` data-cui-rpc="/b"`, `<div id="tips"><p>one</p></div>`+clobber)),
			reload: "the page has changed what is inside form#f"},
		{name: "what the page added to a removed part", first: markup(`<div id="box"><section><p class="tip">one</p></section></div>`), script: `document.querySelector('#box section').append('mine');`, next: markup(`<div id="box"></div>`),
			reload: "the page has changed what the edit removes from div#box"},
		{name: "an open dialog in a form", first: markup(form(` data-cui-rpc="/a"`, `<dialog id="ask"><p>sure?</p></dialog>`)), script: `document.querySelector('#ask').showModal();`, next: markup(form(` data-cui-rpc="/b"`, `<dialog id="ask"><p>sure?</p></dialog>`)),
			reload: "an open dialog or popover is inside what the edit replaces"},
		{name: "an open popover the edit wraps", first: markup(`<div id="box"><div id="pop" popover>x</div></div>`), script: `document.querySelector('#pop').showPopover();`, next: markup(`<div id="box"><section><div id="pop" popover>x</div></section></div>`),
			reload: "an open dialog or popover is inside what the edit replaces"},
		{name: "what the page wrote in a form", first: markup(form(` data-cui-rpc="/a"`, `<p id="tip">one</p>`)), script: `document.querySelector('#tip').firstChild.data = 'mine';`, next: markup(form(` data-cui-rpc="/b"`, `<p id="tip">one</p>`)),
			reload: "the page has changed what is inside form#f", want: map[string]string{texts("#tip"): "one"}},
		{name: "one more field that looks the same", first: markup(`<div id="box"><p><input></p><p><input></p></div>`), script: `document.querySelector('#box input').value = 'typed';`, next: markup(`<div id="box"><section><p><input></p><p><input></p><p><input></p></section></div>`),
			want: map[string]string{`[...document.querySelectorAll('#box input')].map((x) => x.value).join()`: ",,"}},
		{name: "a select gets another default", first: markup(pick("", "")), script: `document.querySelector('#sel').value = 'blue';`, next: markup(pick(" selected", "<option>pink</option>")),
			want: map[string]string{`document.querySelector('#sel').value + document.querySelector('#sel').options.length`: "blue4"}},
		{name: "a select nobody used gets another default", first: markup(pick("", "")), next: markup(pick(" selected", "")), want: map[string]string{`document.querySelector('#sel').value`: "green"}},
		{name: "a focused button is wired differently", first: markup(`<button id="go" data-cui-rpc="/a">Go</button>`), script: `document.querySelector('#go').focus();`, next: markup(`<button id="go" data-cui-rpc="/b">Go</button>`),
			want: map[string]string{`document.activeElement.id + document.activeElement.getAttribute('data-cui-rpc')`: "go/b"}},
	})
}

// Text typed for one record is not left in a form that now sends it to another.
// Kept serial because the "a token" subtest sets b.inModal (mutating the shared widget registry).
func TestHotSwapReloadsForTextTypedForAnotherTarget(t *testing.T) {
	const field = `<input id="nm" name="nm"><input type="checkbox" id="c"><select id="s"><option>one</option><option>two</option></select>`
	form := func(attrs, more string) string {
		return `<form id="f"` + attrs + `>` + field + more + `<button name="reset">x</button></form>`
	}
	hidden := func(v string) string { return form("", `<input type="hidden" name="id" value="`+v+`">`) }
	button := func(id string) string {
		return form("", `<button type="button" data-cui-rpc="/reply" data-param-id="`+id+`">Reply</button>`)
	}
	for name, builds := range map[string][2]string{
		"a form's action":         {form(` action="/t/7"`, ""), form(` action="/t/8"`, "")},
		"a form's request":        {form(` data-cui-rpc="/t/7"`, ""), form(` data-cui-rpc="/t/8"`, "")},
		"a hidden field":          {hidden("7"), hidden("8")},
		"a wrapped form":          {hidden("7"), `<div>` + hidden("8") + `</div>`},
		"a button's request":      {button("7"), button("8")},
		"a field for a component": {form(` action="/t/7"`, string(ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags"}))), form(` action="/t/8"`, string(ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags"})))},
		"a removed button":        {form("", `<button formaction="/t/7">Go</button>`), form("", "")},
		"a part with one request": {`<div data-cui-rpc="/t">` + field + `<input type="hidden" name="id" value="7"></div>`, `<div data-cui-rpc="/t">` + field + `<input type="hidden" name="id" value="8"></div>`},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(builds[0])
			s := newSwapSite(t, b)
			s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').value = 'for seven'; document.querySelector('#c').checked = true; document.querySelector('#s').value = 'two'; undefined`))
			b.raw = fixed(builds[1])
			s.reloadTo(b, "you had typed in nm"+newTarget)
			s.want(`[document.querySelector('#nm').value, document.querySelector('#c').checked, document.querySelector('#s').value].join()`, ",false,one")
		})
	}
	// A value that a component keeps, and what is written outside a field.
	for name, tc := range map[string][2]string{
		"a tag":         {string(ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags"})), `const i = document.querySelector('[data-hui-tag-input-field]'); i.focus(); i.value = 'red'; i.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));`},
		"a rich editor": {`<div contenteditable></div>`, `document.querySelector('#f [contenteditable]').textContent = 'for seven';`},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(form(` action="/t/7"`, tc[0]))
			s := newSwapSite(t, b)
			s.do("wait for the module", chromedp.Sleep(700*time.Millisecond))
			s.do("write", chromedp.Evaluate[chromedp.Void](`(() => { `+tc[1]+` })()`))
			b.raw = fixed(form(` action="/t/8"`, tc[0]))
			s.reloadTo(b, "the page has changed what is inside form#f, and the edit changes what it sends, or where")
		})
	}
	// Another form's value differs in every render, under the same name.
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
		s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').value = 'for seven'; undefined`))
		b.raw = page("t8")
		s.reloadTo(b, "you had typed in nm"+newTarget)
	})
	t.Run("a field left empty", func(t *testing.T) {
		b := firstBuild()
		b.raw = fixed(form(` action="/t/7"`, ""))
		s := newSwapSite(t, b)
		s.do("focus", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').focus()`))
		b.raw = fixed(form(` action="/t/8"`, ""))
		s.swapTo(b)
		s.want(`document.activeElement.id`, "nm")
	})
	// A page's own token and a panel's are drawn for every render.
	t.Run("a token that went", func(t *testing.T) {
		var renders atomic.Int64
		b := firstBuild()
		b.raw = func() string {
			return form("", fmt.Sprintf(`<input type="hidden" name="csrf" value="t%d">`, renders.Add(1)))
		}
		s := newSwapSite(t, b)
		s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').value = 'hello'; undefined`))
		b.raw = fixed(form("", ""))
		s.swapTo(b)
		s.want(`document.querySelector('#nm').value`, "hello")
	})
	t.Run("a token", func(t *testing.T) {
		var renders atomic.Int64
		token := func(name string) string {
			return fmt.Sprintf(`<input type="hidden" name="%s" value="t%d">`, name, renders.Add(1))
		}
		b := firstBuild()
		b.inModal = func() string { return `<form id="in-quick">` + token("panel") + `<input id="q"></form>` }
		s := newSwapSite(t, b)
		b.raw = func() string { return form("", `<input type="hidden" name="id" value="7">`+token("page")) }
		s.swapTo(b)
		s.do("open the modal", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#q")))
		s.wait(`document.activeElement.id === 'q'`)
		s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').value = 'page'; document.querySelector('#q').value = 'panel'; undefined`))
		for _, b.greeting = range []string{"one", "two"} {
			s.swapTo(b)
			s.want(`['nm', 'q', 'greeting'].map((id) => { const x = document.getElementById(id); return x.value || x.textContent; }).join()`, "page,panel,"+b.greeting)
		}
		// The same field, once the render no longer fills it anew.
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
			s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').value = 'eight'; undefined`))
		}
	})
}

// hearWarnings keeps the last console warning in window.__warned.
const hearWarnings = `(() => { const warn = console.warn; console.warn = (...a) => { window.__warned = a.join(' '); warn(...a); }; })();`

// What was typed in one record's field does not end up in another's.
func TestHotSwapClearsTextOfARecordThatWent(t *testing.T) {
	t.Parallel()
	li := func(n string) string { return `<li>` + n + ` <input name="qty"></li>` }
	options := func(two string) func(string) string {
		return func(n string) string {
			return `<li>` + n + ` <input name="qty"><select><option>one</option><option>` + two + `</option></select></li>`
		}
	}
	card := func(n string) string { return `<div class="card"><p>` + n + `</p><input name="qty"></div>` }
	own := func(n string) string { return `<div class="card"><p>x</p><input name="qty-` + n + `"></div>` }
	label := func(text string) func(string) string {
		return func(n string) string {
			return `<div class="card"><p>` + n + `</p><label>` + text + ` <input name="qty"></label></div>`
		}
	}
	field := func(text string) func(string) string {
		return func(n string) string {
			return `<div class="field">` + strings.Replace(n, "bob", text, 1) + ` <input name="` + n + `"></div>`
		}
	}
	const values = `[...document.querySelectorAll('#list input')].map((x) => x.value).join()`
	list := func(row func(string) string, names ...string) string {
		out := `<div id="list">`
		for _, n := range names {
			out += row(n)
		}
		return out + `</div>`
	}
	const gone = saysDropped
	for name, tc := range map[string]struct{ first, next, want, warned string }{
		"rows":                     {list(li, "ann", "bob", "cid"), list(li, "ann", "dee", "cid"), "a,,c", gone + "qty"},
		"plain elements":           {list(card, "ann", "bob", "cid"), list(card, "ann", "dee", "cid"), "a,,c", gone + "qty"},
		"fields without a name":    {strings.ReplaceAll(list(li, "ann", "bob", "cid"), ` name="qty"`, ""), strings.ReplaceAll(list(li, "ann", "dee", "cid"), ` name="qty"`, ""), "a,,c", gone + "input"},
		"a row alone":              {list(li, "bob"), list(li, "dee"), "", gone + "qty"},
		"fields named by record":   {list(own, "ann", "bob", "cid"), list(own, "ann", "dee", "cid"), "a,,c", gone + "qty-bob"},
		"rows in one form":         {`<form>` + list(li, "ann", "bob", "cid") + `</form>`, `<form>` + list(li, "ann", "dee", "cid") + `</form>`, "a,,c", gone + "qty"},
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
			s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings+`document.querySelectorAll('#list input').forEach((x) => { const who = x.closest('li, div').textContent.trim(); x.value = who[+(who[0] === '1')]; if (x.name.startsWith('qty-')) x.value = x.name[4]; }); undefined`))
			b.raw = fixed(tc.next)
			s.swapTo(b)
			s.want(values, tc.want)
			s.want(`window.__warned || ''`, tc.warned)
		})
	}
	t.Run("a hidden field that names the record", func(t *testing.T) {
		b := firstBuild()
		row := func(n string) string {
			return `<li>` + n + ` <input name="qty"><input type="hidden" name="id" value="` + n + `"></li>`
		}
		b.raw = fixed(list(row, "ann", "bob"))
		s := newSwapSite(t, b)
		s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('#list [name="qty"]').forEach((x, i) => { x.value = i + 1; }); undefined`))
		b.raw = fixed(list(row, "ann", "dee"))
		s.swapTo(b)
		s.want(values, "1,ann,,dee")
	})
	t.Run("a hidden field a script set", func(t *testing.T) {
		b := firstBuild()
		row := func(n string) string { return `<li>` + n + ` <input type="hidden" id="h" value="0"></li>` }
		b.raw = fixed(list(row, "bob"))
		s := newSwapSite(t, b)
		s.do("set", chromedp.Evaluate[chromedp.Void](hearWarnings+`document.querySelector('#h').value = '5'; undefined`))
		b.raw = fixed(list(row, "dee"))
		s.swapTo(b)
		s.want(`document.querySelector('#h').value + (window.__warned || '')`, "0")
	})
}

// Some parts of a page change without an edit. An edit beside one of them is
// about something else.
func TestHotSwapEditsBesideWhatChangesOnItsOwn(t *testing.T) {
	t.Parallel()
	const old = `<b id="old">x</b>`
	var ids atomic.Int64
	counted := func() string { return fmt.Sprintf(`<i id="tip-%x">x</i><p id="who">ann</p>`, 0x87+ids.Add(1)) }
	next := func(v string) func(*swapBuild) { return markup(strings.Replace(v, ">x<", ">y<", 1)) }
	cases := []swapCase{
		{name: "the page's own part", first: func(b *swapBuild) { b.head, b.raw = `<header id="top">one</header>`, fixed(`<p id="who">ann</p>`) }, script: `document.querySelector('#who').textContent = 'yan';`,
			next: func(b *swapBuild) { b.head = `<header id="top">two</header>` }, want: map[string]string{texts("#top, #who"): "two,yan"}},
		{name: "an id counted in hex, beside a part the page changed", first: func(b *swapBuild) { b.head, b.raw = `<header id="top">one</header>`, counted }, script: `document.querySelector('#who').textContent = 'yan';`,
			next: func(b *swapBuild) { b.head = `<header id="top">two</header>` }, want: map[string]string{texts("#top, #who"): "two,yan"}},
		{name: "an edit in the header, which the page changed", first: func(b *swapBuild) { b.head = `<header id="top"><i id="who">ann</i><b>x</b></header>` }, script: `document.querySelector('#who').textContent = 'yan';`,
			next: func(b *swapBuild) { b.head = `<header id="top"><i id="who">ann</i><b>y</b></header>` }, reload: "the page has changed i#who"},
		{name: "a node a script put in the body", first: func(b *swapBuild) { b.head = `<header id="top">one</header>` }, script: `document.body.append(Object.assign(document.createElement('p'), { textContent: 'mine', id: 'mine' }));`,
			next: func(b *swapBuild) { b.head = `<header id="top">two</header>` }, want: map[string]string{texts("#top, #mine"): "two,mine"}},
		{name: "words a script added in a dialog", first: markup(`<dialog id="dlg"><b id="old">x</b></dialog>`), script: `document.querySelector('#dlg').append('yan');`,
			next: next(`<dialog id="dlg"><b id="old">x</b></dialog>`), reload: "the page has changed dialog#dlg"},
		{name: "a part a script changed and took out", first: markup(`<p id="who">ann</p>` + old), script: `const x = document.querySelector('#who'); x.textContent = 'yan'; x.remove();`,
			next: next(`<p id="who">ann</p>` + old), want: map[string]string{texts("#who, #old"): "y"}},
		{name: "records in another order on the server", first: func(b *swapBuild) {
			b.raw = afterTheLoad(`<div><p>ann</p><p>bob</p></div>`+old, `<div><p>bob</p><p>ann</p></div>`+old)
		}, next: next(`<div><p>bob</p><p>ann</p></div>` + old), reload: "two renders of the last build differ in"},
		{name: "the header", first: func(b *swapBuild) { b.head, b.raw = `<header id="top">one</header>`, fixed(old) }, script: `document.querySelector('#top').textContent = 'mine';`,
			next: next(old), want: map[string]string{texts("#top, #old"): "mine,y"}},
		{name: "a part a script moved into a dialog", first: markup(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), script: `document.querySelector('#dlg').append(document.querySelector('#mv')); document.querySelector('#dlg').showModal();`,
			next: next(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), want: map[string]string{texts("#dlg #mv, #old"): "ann,y"}},
		{name: "words that a filter marked", first: markup(`<p id="mk">Reactivity</p>` + old), script: `document.querySelector('#mk').innerHTML = 'Re<mark>act</mark>ivity';`,
			next: next(`<p id="mk">Reactivity</p>` + old), want: map[string]string{`document.querySelector('#mk').innerHTML`: "Re<mark>act</mark>ivity", texts("#old"): "y"}},
		{name: "other words with a mark", first: markup(`<p id="mk">ann</p>` + old), script: `document.querySelector('#mk').innerHTML = '<mark>yan</mark>';`,
			next: next(`<p id="mk">ann</p>` + old), reload: "the page has changed p#mk"},
		{name: "an edit to words that a filter marked", first: markup(`<p id="mk">Reactivity</p>`), script: `document.querySelector('#mk').innerHTML = 'Re<mark>act</mark>ivity';`,
			next: markup(`<p id="mk">Signals</p>`), reload: "the page has changed the text the edit touches", want: map[string]string{texts("#mk"): "Signals"}},
		{name: "a part a script moved elsewhere", first: markup(`<div id="slot"><p id="mv">ann</p></div><div id="to"></div>` + old), script: `document.querySelector('#to').append(document.querySelector('#mv'));`,
			next: next(`<div id="slot"><p id="mv">ann</p></div><div id="to"></div>` + old), reload: "the page has changed div#slot"},
		{name: "a changed part in a dialog", first: markup(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), script: `document.querySelector('#mv').firstChild.data = 'yan'; document.querySelector('#dlg').append(document.querySelector('#mv'));`,
			next: next(`<div id="slot"><p id="mv">ann</p></div><dialog id="dlg"><i>i</i></dialog>` + old), reload: "the page has changed p#mv"},
		{name: "a picture in place of another", first: markup(`<div id="pic"><source src="/ann.png"></div>` + old), script: `document.querySelector('#pic').innerHTML = '<source src="/yan.png">';`,
			next: next(`<div id="pic"><source src="/ann.png"></div>` + old), reload: "the page has changed div#pic"},
		{name: "a picture in place of a space", first: markup(`<p id="pic"> </p>` + old), script: `document.querySelector('#pic').innerHTML = '<svg></svg>';`,
			next: next(`<p id="pic"> </p>` + old), want: map[string]string{texts("#old"): "y"}},
		{name: "words the page shows already", first: markup(`<p id="tip">one</p>` + old), script: `document.querySelector('#tip').firstChild.data = 'two';`,
			next: next(`<p id="tip">two</p>` + old), want: map[string]string{texts("#tip, #old"): "two,y"}},
	}
	for _, v := range []string{`<dialog>mine</dialog>`, `<p popover>mine</p>`, `<p data-cui-widget="own">mine</p>`} {
		cases = append(cases, swapCase{name: "added " + v, first: markup(`<div id="part"></div>` + old), script: `document.querySelector('#part').innerHTML = ` + fmt.Sprintf("%q", v), next: next(`<div id="part"></div>` + old), want: map[string]string{texts("#part, #old"): "mine,y"}})
	}
	// What the runtime writes in, a region or a component's readout.
	for _, attrs := range []string{
		`data-cui-outlet="x"`, `data-cui-area="x"`, `data-cui-widget="own"`, `data-island="x"`, `data-cui-poll="60s" data-cui-poll-src="/feed"`,
		`data-cui-live="x"`, `data-cui-live-field="x"`, `data-cui-signal="x"`, `role="status"`, `role="alert"`, `role="log"`, `role="timer"`, `aria-live="polite"`,
		`data-cui-comp="cui-sheet-pill"`, `data-hui-resizable-size`,
	} {
		v := `<div id="part" ` + attrs + `>ann</div>` + old
		cases = append(cases, swapCase{name: attrs, first: markup(v), script: `document.querySelector('#part').textContent = 'yan';`, next: next(v), want: map[string]string{texts("#part, #old"): "yan,y"}})
	}
	v := `<div id="part" data-cui-signal="x" data-cui-signal-mode="attr" data-cui-signal-attr="title" title="ann">ann</div>` + old
	cases = append(cases,
		swapCase{name: "an attribute a signal writes", first: markup(v), script: `window.__gofastr.setSignal('x', 'mine');`, next: next(v), want: map[string]string{`document.querySelector('#part').title`: "mine", texts("#old"): "y"}},
		swapCase{name: "a removed part with an attribute a signal writes", first: markup(`<div id="box">` + v + `</div>`), script: `window.__gofastr.setSignal('x', 'mine'); document.querySelector('#part').textContent = 'yan';`, next: markup(`<div id="box"></div>`), reload: "the page has changed what the edit removes from div#box"},
		swapCase{name: "the text beside an attribute a signal writes", first: markup(v), script: `document.querySelector('#part').textContent = 'yan';`, next: next(v), reload: "the page has changed div#part"},
	)
	// An attribute that names a record or an address, and one that does not.
	for _, el := range []string{
		`<a href="7">`, `<source src="7">`, `<img alt="7">`, `<i title="7">`, `<form action="7">`, `<form method="get">`, `<button formaction="7">`, `<button formmethod="get">`,
		`<i data-cui-rpc="7">`, `<i data-cui-rpc="/x" data-cui-rpc-method="7">`, `<i data-cui-rpc="/x" data-cui-rpc-body="7">`, `<i data-param-id="7">`, `<i id="7">`,
		`<i class="7">`, `<i aria-expanded="7">`, `<i data-state="7">`,
	} {
		v, name := `<div id="part">`+el+`</div>`+old, el[strings.LastIndex(el, " ")+1:strings.LastIndex(el, "=")]
		c := swapCase{name: el, first: markup(v), script: `document.querySelector('#part').firstChild.setAttribute('` + name + `', 'post');`, next: next(v), reload: "the page has changed "}
		if name == "class" || name == "aria-expanded" || name == "data-state" {
			c.reload = ""
		}
		cases = append(cases, c)
	}
	// The same, when it is the server that answers the second request with it.
	for attrs, reload := range map[string]string{
		`class="%"`: "", `style="top: %px"`: "", `nonce="%"`: "", `aria-current="%"`: "", `data-cui-live-tag="%"`: "",
		`data-id="%"`: "two renders of the last build differ in div#part", `aria-label="%"`: "two renders of the last build differ in div#part",
	} {
		v := `<div id="part" ` + attrs + `>ann</div>` + old
		cases = append(cases, swapCase{name: "a second render with another " + attrs, first: func(b *swapBuild) {
			b.raw = afterTheLoad(strings.ReplaceAll(v, "%", "1"), strings.ReplaceAll(v, "%", "2"))
		}, next: next(strings.ReplaceAll(v, "%", "2")), reload: reload})
	}
	// A clock shows the same second twice, and an attribute may hold one too.
	for name, v := range map[string]string{"a clock": `<p id="at">%</p>`, "an address with the time": `<a id="at" href="/f?t=%">f</a>`} {
		var second atomic.Int64
		clock := func(rest string) func() string {
			return func() string {
				second.CompareAndSwap(0, time.Now().UnixMilli())
				n := (time.Now().UnixMilli() - second.Load() + 999) / 1000
				return strings.Replace(v, "%", fmt.Sprint(n), 1) + rest
			}
		}
		cases = append(cases, swapCase{name: name, first: func(b *swapBuild) { b.raw = clock(old) }, next: func(b *swapBuild) { b.raw = clock(`<b id="old">y</b>`) }, want: map[string]string{texts("#old"): "y"}})
	}
	runSwapCases(t, cases)
}

func TestHotSwapSaysWhichTextItDropped(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw = fixed(`<p><input name="old-field"><input type="hidden" name="set"></p>`)
	s := newSwapSite(t, b)
	s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings+`document.querySelector('[name=old-field]').value = 'typed'; document.querySelector('[name=set]').value = 'by the page'; undefined`))
	b.raw = fixed(`<p>no field</p>`)
	s.swapTo(b)
	s.wait(`window.__warned`)
	s.want(`window.__warned`, "[gofastr] the edit replaced a field you had typed in: old-field")
}

// policy is one that names what a render drew for its own inline blocks.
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
	runSwapCases(t, []swapCase{
		{name: "a style attribute the CSP refuses on load",
			first: func(b *swapBuild) {
				b.header = http.Header{"Content-Security-Policy": {"style-src-attr 'none'"}}
				b.raw = fixed(`<div id="box"><p id="styled">x</p></div>`)
			},
			next: markup(`<div id="box"><p id="styled" style="top: 1px">x</p><p id="more" style="top: 1px">y</p></div>`),
			want: map[string]string{tops: "auto,auto", `document.querySelector('#more').getAttribute('style')`: "top: 1px"}},
		{name: "a style attribute", first: markup(`<div id="box"><p id="styled">x</p></div>`), next: markup(`<div id="box"><p id="styled" style="top: 1px">x</p><p id="more" style="top: 1px">y</p></div>`),
			want: map[string]string{tops: "1px,1px"}},
		{name: "an attribute every render changes", first: each(`<time id="at" datetime="%">today</time>`), next: each(`<time id="at" datetime="%">today</time>`),
			want: map[string]string{`parseInt(document.querySelector('#at').getAttribute('datetime')) > 1`: "true"}},
		{name: "words every render changes", first: each(`<p id="tip">tip-%a</p>`), next: markup(`<p id="tip">another tip</p>`), want: map[string]string{texts("#tip"): "another tip"}},
		{name: "a form token every render changes", first: each(`<input type="hidden" id="token" value="%">`), next: markup(`<input type="hidden" id="token" value="new">`), want: map[string]string{`document.querySelector('#token').value`: "new"}},
		{name: "a hidden input the page set", first: markup(`<input type="hidden" id="token" value="1">`), script: `document.querySelector('#token').value = 'mine';`, next: markup(`<input type="hidden" id="token" value="2">`),
			reload: "the page has changed value on input#token since it loaded", want: map[string]string{`document.querySelector('#token').value`: "2"}},
		{name: "an attribute the page changed", first: markup(`<p id="tip" title="one">x</p>`), script: `document.querySelector('#tip').title = 'mine';`, next: markup(`<p id="tip" title="two">x</p>`),
			reload: "the page has changed title on p#tip since it loaded", want: map[string]string{`document.querySelector('#tip').title`: "two"}},
		{name: "an attribute the edit removes", first: markup(`<p id="tip" title="one">x</p>`), next: markup(`<p id="tip">x</p>`), want: map[string]string{`document.querySelector('#tip').hasAttribute('title')`: "false"}},
		{name: "a class that reads like a counted id", first: each(`<p id="field-%">x</p><p id="size" class="field-small">y</p>`), next: each(`<p id="field-%">x</p><p id="size" class="field-large">y</p>`),
			want: map[string]string{`document.querySelector('#size').className`: "field-large"}},
		{name: "a class that reads like an id counted in letters", first: letters(`<p id="field-%">x</p><p id="size" class="field-small">y</p>`), next: letters(`<p id="field-%">x</p><p id="size" class="field-large">y</p>`),
			want: map[string]string{`document.querySelector('#size').className`: "field-large"}},
		{name: "an event handler in a polled region", first: markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed"><p id="tip" onclick="a()">x</p></div>`), next: markup(`<div data-cui-poll="60s" data-cui-poll-src="/feed"><p id="tip" onclick="b()">x</p></div>`), reload: "onclick on p#tip changed"},
		{name: "an event handler attribute", first: markup(`<p id="tip" onclick="a()">x</p>`), next: markup(`<p id="tip" onclick="b()">x</p>`), reload: "onclick on p#tip changed"},
		{name: "a shadow root", first: markup(`<div id="box"></div>`), next: markup(`<div id="box"><div id="host"><template shadowrootmode="open"><b>in</b></template></div></div>`),
			reload: "a shadow root in the page changed", want: map[string]string{`document.querySelector('#host').shadowRoot.textContent`: "in"}},
		{name: "a template", first: markup(`<template id="tpl"><b>one</b></template>`), next: markup(`<template id="tpl"><b>two</b></template>`), want: map[string]string{`document.querySelector('#tpl').content.textContent`: "two"}},
		{name: "a style block in the body", first: markup(`<style>#tip { color: red }</style>`), next: markup(`<style>#tip { color: blue }</style>`), reload: "a <style> in the page body changed"},
		{name: "a style block new to the body", first: markup(`<div id="box"></div>`), next: markup(`<div id="box"><section><style>#tip { color: blue }</style></section></div>`), reload: "a <style> in the page body changed"},
		{name: "a stricter policy", first: func(b *swapBuild) {}, next: func(b *swapBuild) { b.header = http.Header{"Content-Security-Policy": {"img-src 'none'"}} }, reload: "the page's security headers changed"},
		{name: "what a frame shows", first: markup(`<iframe title="x" srcdoc="one"></iframe>`), next: markup(`<iframe title="x" srcdoc="two"></iframe>`), reload: "srcdoc on iframe changed"},
		{name: "another permissions policy", first: func(b *swapBuild) {}, next: func(b *swapBuild) { b.header = http.Header{"Permissions-Policy": {"camera=(self)"}} }, reload: "the page's security headers changed"},
		{name: "another opener policy", first: func(b *swapBuild) {}, next: func(b *swapBuild) { b.header = http.Header{"Cross-Origin-Opener-Policy": {"unsafe-none"}} }, reload: "the page's security headers changed"},
		{name: "another embedder policy", first: func(b *swapBuild) {}, next: func(b *swapBuild) { b.header = http.Header{"Cross-Origin-Embedder-Policy": {"credentialless"}} }, reload: "the page's security headers changed"},
		{name: "another referrer policy", first: func(b *swapBuild) {}, next: func(b *swapBuild) { b.header = http.Header{"Referrer-Policy": {"no-referrer"}} }, reload: "the page's security headers changed"},
		{name: "a policy with a nonce and a hash", first: policy("a"), next: policy("b"),
			// Another policy in the head would count beside the first.
			want: map[string]string{`[...document.querySelectorAll('meta[http-equiv]')].map((m) => m.content).join()`: "img-src 'self' 'nonce-a'"}},
		{name: "a policy in the head", first: func(b *swapBuild) { b.head = `<meta http-equiv="Content-Security-Policy" content="img-src *">` }, next: func(b *swapBuild) { b.head = `<meta http-equiv="Content-Security-Policy" content="img-src 'none'">` }, reload: "the page's security headers changed"},
		{name: "a style block in the head", first: func(b *swapBuild) { b.head = `<style>#tip { color: red }</style>` }, next: func(b *swapBuild) { b.head = `<style>#tip { color: blue }</style>` }, reload: "a <style> in the head changed"},
		{name: "a script turns into a module", first: markup(`<script src="/extra.js?m"></script>`), next: markup(`<script src="/extra.js?m" type="module"></script>`), reload: "the page's scripts changed"},
		{name: "another script", first: func(*swapBuild) {}, next: markup(`<script src="/extra.js?more"></script>`), reload: "the page's scripts changed"},
		{name: "a title and the head's facts",
			first: func(b *swapBuild) {
				b.head = `<meta name="x-note" content="one"><meta name="x-gone" content="1"><link rel="canonical" href="/one">`
			},
			next: func(b *swapBuild) {
				b.title, b.head = "Start", `<meta name="x-note" content="two"><meta name="x-new" content="1"><link rel="canonical" href="/two">`
			},
			want: map[string]string{
				`document.title.startsWith('Start')`: "true",
				`['x-note', 'x-gone', 'x-new'].map((n) => document.querySelector('meta[name=' + n + ']')?.content).join()`: "two,,1",
				`[...document.querySelectorAll('link[rel=canonical]')].map((l) => l.getAttribute('href')).join()`:          "/two",
			}},
	})
}

// A counter starts over in the new process, so an id the new build counts out
// can be on the page already.
func TestHotSwapGivesNewMarkupItsOwnIDs(t *testing.T) {
	t.Parallel()
	block := func(n int, label string) string {
		return fmt.Sprintf(`<section><h2 id="block-%d">%s</h2><pre aria-labelledby="block-%d">code</pre></section>`, n, label, n)
	}
	refs := false
	process := func(labels ...string) func() string {
		var n atomic.Int64
		refs := refs
		return func() string {
			out := ""
			for _, l := range labels {
				i := int(n.Add(1))
				out += block(i, l)
				if refs {
					out = strings.TrimSuffix(out, `</section>`) + fmt.Sprintf(`<a href="#block-%d">up</a></section>`, i)
				}
			}
			return `<div id="blocks">` + out + `</div>`
		}
	}
	const named = `[...document.querySelectorAll('#blocks pre')].map((x) => document.getElementById(x.getAttribute('aria-labelledby')).textContent).join()`
	const unique = `new Set([...document.querySelectorAll('[id]')].map((x) => x.id)).size === document.querySelectorAll('[id]').length`
	b := firstBuild()
	b.raw = process("one", "two")
	s := newSwapSite(t, b)
	s.do("hold on to a node", chromedp.Evaluate[chromedp.Void](`window.__first = document.querySelector('#blocks section')`))
	b.raw = process("zero", "one", "two")
	s.swapTo(b)
	s.want(named, "zero,one,two")
	s.want(unique, "true")
	b.raw = process("zero", "half", "one", "two!")
	s.swapTo(b)
	s.want(named, "zero,half,one,two!")
	s.want(unique, "true")
	s.want(`window.__first === document.querySelectorAll('#blocks section')[2]`, "true")

	// New markup names an element the page kept by the id it has there.
	refs = true
	b.raw = process("zero", "half", "one", "two?")
	s.swapTo(b)
	s.want(`[...document.querySelectorAll('#blocks a')].map((x) => document.querySelector(x.getAttribute('href')).textContent).join()`, "zero,half,one,two?")
	s.want(`window.__first === document.querySelectorAll('#blocks section')[2]`, "true")

	// A fixed id that turns into a counted one is an edit.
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
		{name: "the seed changes", first: page("1", shown("1")+attr("1")), script: set, next: page("2", shown("2")+attr("2")),
			want: map[string]string{`window.__gofastr.getSignal('n') + '/' + document.querySelector('#box b').textContent + '/' + document.querySelector('#at').title`: "2/2/2"}},
		{name: "an element that shows it is new", first: page("1", shown("1")), script: set, next: page("1", shown("1")+`<i data-cui-signal="n">1</i>`),
			want: map[string]string{texts("#box [data-cui-signal]"): "5,5", `window.__gofastr.getSignal('n')`: "5"}},
		{name: "an element that shows it is replaced", first: page("1", `<div data-cui-rpc="/a">`+shown("1")+`</div>`), script: set, next: page("1", `<div data-cui-rpc="/b">`+shown("1")+`</div>`),
			want: map[string]string{texts("#box [data-cui-rpc=\"/b\"]"): "5"}},
		{name: "a row that shows it", first: page("1", `<ul><li>`+shown("1")+`<i id="x">x</i></li></ul>`), script: set, next: page("1", `<ul><li>`+shown("1")+`<i id="x" title="t">x</i></li></ul>`),
			want: map[string]string{texts("#box b") + ` + document.querySelector('#x').title`: "5t"}},
	})
}

func TestHotSwapWidgets(t *testing.T) {
	openQuick := func(s *swapSite) {
		s.do("open the modal", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
		s.wait(`document.activeElement.id === 'quick-in'`)
	}
	t.Run("an open one set up differently", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		openQuick(s)
		b.stuck = true
		s.reloadTo(b, "the open quick widget is set up differently")
	})
	t.Run("a panel shown from the start", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		s.do("add a node to the body, as an overlay does", chromedp.Evaluate[chromedp.Void](`document.body.append(document.createElement('div'))`))
		b.panel = "one"
		s.swapTo(b)
		s.wait(`document.querySelector('#side-note')?.checkVisibility()`)
		b.panel = "two"
		s.swapTo(b)
		s.want(texts("#side-note"), "two")
		s.do("close it", chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('side')`))
		s.wait(`!document.querySelector('#side-note')?.checkVisibility()`)
		b.greeting = "edited"
		s.swapTo(b)
		s.do("let a mount land", chromedp.Sleep(300*time.Millisecond))
		s.want(`!!document.querySelector('#side-note')?.checkVisibility()`, "false")
	})
	t.Run("a closed one that left the page", func(t *testing.T) {
		b := firstBuild()
		b.extra, b.panel, b.shut = true, "one", true
		s := newSwapSite(t, b)
		const known = `Object.keys(window.__gofastr._widgetCatalog).sort().join()`
		s.wait(known + ` === 'quick,second,side'`)
		s.do("fail the next question about widgets", chromedp.Evaluate[chromedp.Void](`(() => {
			const G = window.__gofastr, get = G.fetch || window.fetch;
			G.fetch = (url, init) => (String(url).includes('/__gofastr/widgets') ? (G.fetch = get, Promise.resolve(new Response('', { status: 500 }))) : get(url, init));
		})()`))
		b.elsewhere = true
		s.swapTo(b)
		s.want(known, "quick,second,side")
		b.greeting = "edited"
		s.swapTo(b)
		s.want(known, "quick,side")
		s.do("ask for it", chromedp.Evaluate[chromedp.Void](`window.__gofastr.openWidget('second')`))
		s.want(`!!document.querySelector('#second-title')`, "false")
	})
	t.Run("an open one with nothing to compare", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		s.do("keep no widget markup", chromedp.Evaluate[chromedp.Void](`window.addEventListener('fui:widget-open', () => { window.__gofastr._chromeCache = {}; }, true)`))
		openQuick(s)
		b.greeting = "edited"
		s.reloadTo(b, "the open quick widget has nothing to compare with")
	})
	t.Run("the first panel of a page", func(t *testing.T) {
		b := firstBuild()
		s := newSwapSite(t, b)
		s.do("open the other page", chromedp.Navigate(s.srv.URL+"/other"), chromedp.WaitVisible(chromedp.CSS("#panel")))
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
	// The poll's region holds something else on every render, so the edit
	// beside it goes in.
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
	s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('li [name="qty"]').forEach((x) => { x.value = '7'; }); undefined`))
	b.raw = fixed(table("two"))
	s.swapTo(b)
	s.want(`[...document.querySelectorAll('.two li [name="qty"]')].filter((x) => x.value === '7').length`, "120")
}

// Weighing each row of a table against each other row takes a second when that
// is slow, or when the table is long. The two sizes are on either side of the
// limit from which rows are no longer weighed, and neither may take many times
// as long as the other, on any machine.
func TestHotSwapIsQuickInATableOfAnyLength(t *testing.T) {
	t.Parallel()
	const listen = `(() => { const info = console.info; window.__took = []; console.info = (...a) => { const ms = / in, (\d+) ms$/.exec(a[0]); if (ms) window.__took.push(+ms[1]); info(...a); }; })()`
	took := map[int]int{}
	for _, rows := range []int{490, 2000} {
		b := firstBuild()
		b.raw = fixed(longTable("a", rows))
		s := newSwapSite(t, b)
		s.do("listen", chromedp.Evaluate[chromedp.Void](listen))
		for _, class := range []string{"b", "c", "d"} {
			b.raw = fixed(longTable(class, rows))
			s.swapTo(b)
		}
		s.wait(`window.__took.length === 3`)
		ms, err := strconv.Atoi(s.eval(`Math.min(...window.__took)`))
		if err != nil {
			t.Fatal(err)
		}
		took[rows] = ms
	}
	t.Logf("490 rows took %d ms, 2000 rows %d ms", took[490], took[2000])
	if took[490] > 4*took[2000] || took[2000] > 4*took[490] {
		t.Errorf("490 rows took %d ms and 2000 rows %d ms, want neither to take four times the other", took[490], took[2000])
	}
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

// A region the page drew again may look the same and be about another record,
// which only the region beside it says.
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
	reloaded := map[string]string{texts("#who, #acts a"): "ann,Delete"}
	runSwapCases(t, []swapCase{
		{name: "two signals", first: was(signals), script: `window.__gofastr.setSignal('who', 'yan'); window.__gofastr.setSignal('acts', '<button>Follow</button>');`, next: next(signals), reload: "the page has changed h2#who", want: reloaded},
		{name: "two islands", first: was(islands), script: who + again, next: next(islands), reload: "the page has changed div#who", want: reloaded},
		{name: "two islands, one known by its picture", first: was(strings.Replace(islands, "<h2>ann</h2>", `<img alt="ann" src="data:,">`, 1)), script: `document.querySelector('#who img').alt = 'yan';` + again,
			next: next(strings.Replace(islands, "<h2>ann</h2>", `<img alt="ann" src="data:,">`, 1)), reload: "the page has changed div#who"},
		{name: "two polled regions", first: was(polls), script: who + again, next: next(polls), reload: "the page has changed div#who", want: reloaded},
		{name: "a polled region that looks different too", first: was(polls), script: who + `document.querySelector('#acts').innerHTML = '<button>Unfollow</button>';`, next: next(polls), reload: "the page has changed div#who", want: reloaded},
		{name: "a plain part that a script drew again", first: was(strings.Replace(islands, ` data-island="acts"`, "", 1)), script: who + again, next: next(strings.Replace(islands, ` data-island="acts"`, "", 1)), reload: "the page has changed div#who", want: reloaded},
		{name: "only the edited one drawn again", first: was(islands), script: again, next: next(islands), want: reloaded},
		{name: "only the other one drawn again", first: was(islands), script: who, next: next(islands), want: map[string]string{texts("#who, #acts a"): "yan,Delete"}},
		{name: "the other one shows the new build already", first: was(islands), script: who + `document.querySelector('#acts').innerHTML = '<button>Follow</button><a href="/delete/ann">Delete</a>';`, next: next(islands), want: map[string]string{texts("#who, #acts a"): "yan,Delete"}},
		{name: "a region outside main", first: func(b *swapBuild) {
			b.head = `<header><div id="who" data-island="who"><h2>ann</h2></div></header>`
			was(`<div id="acts" data-island="acts"><button>Follow</button>%</div>`)(b)
		}, script: who + again, next: next(`<div id="acts" data-island="acts"><button>Follow</button>%</div>`), want: map[string]string{texts("#who, #acts a"): "yan,Delete"}},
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
		s.do("note the button", chromedp.Evaluate[chromedp.Void](`window.__was = document.querySelector('#acts button')`))
		s.wait(`document.querySelector('#who').textContent === 'yan' && !window.__was.isConnected`)
		next(live)(&b)
		s.reloadTo(b, "the page has changed div#who")
	})
}

// A server action's answer is not in the page's own render, so an edit to it
// cannot be compared. The console says the region is from the last build.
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
	const listen = `(() => { const info = console.info; console.info = (...a) => { (window.__said ||= []).push(a.join(' ')); info(...a); }; })()`
	s.do("find", chromedp.Evaluate[chromedp.Void](listen), chromedp.Click(chromedp.CSS("#find")), chromedp.WaitVisible(chromedp.CSS("#hit")))
	b.greeting = "edited"
	s.swapTo(b)
	s.wait(`window.__said?.length === 2`)
	s.want(`window.__said[0].startsWith('[gofastr] swapped the new build in, ')`, "true")
	s.want(`window.__said[1]`, "[gofastr] still from the last build, until the server sends it again: div#found")
	s.want(texts("#hit"), "hit")
}
