package dev_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/router"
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

func runSwapCases(t *testing.T, cases []swapCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := firstBuild()
			tc.first(&b)
			s := newSwapSite(t, b)
			if tc.script != "" {
				s.do("change the page", chromedp.Evaluate[chromedp.Void](`(() => { `+tc.script+` })()`))
			}
			tc.next(&b)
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
	const links = `[...document.querySelectorAll('#people li')].map((x) => x.textContent + x.querySelector('a').getAttribute('href')).join()`
	const both = "annDelete/delete/ann,bobDelete/delete/bob"
	redraw := func(markup string) string {
		return `document.querySelector('#people').innerHTML = ` + fmt.Sprintf("%q", markup) + `;`
	}
	runSwapCases(t, []swapCase{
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
			reload: "the page has changed the row the edit touches",
			want:   map[string]string{links: both},
		},
		{
			name:   "rows the page rewrote in place get an attribute",
			first:  markup(people(func(n string) string { return name(n) + `<a>Delete</a>` }, "ann", "bob")),
			script: `document.querySelectorAll('#people span').forEach((x, i) => { x.firstChild.data = ['yan', 'zoe'][i]; });`,
			next:   markup(people(withLink, "ann", "bob")),
			reload: "the page has changed the row the edit touches",
			want:   map[string]string{links: both},
		},
		{
			name:   "rows that changed on the server right after the load",
			first:  func(b *swapBuild) { b.raw = afterTheLoad(people(name, "12"), people(name, "13")) },
			next:   markup(people(withLink, "13")),
			reload: "the page has changed the row the edit touches",
			want:   map[string]string{links: "13Delete/delete/13"},
		},
		{
			name:   "other words in a row the page rewrote in place",
			first:  markup(people(note("old"), "ann", "bob")),
			script: `document.querySelector('#people span').firstChild.data = 'yan';`,
			next:   markup(people(note("new"), "ann", "bob")),
			reload: "the page has changed the row the edit touches",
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
			reload: "the page has changed the list the edit touches in ul#people",
			want:   map[string]string{texts("#people li"): "ann,bob"},
		},
		{
			name:   "a row added to a list the page added to",
			first:  markup(people(name, "ann")),
			script: `const l = document.querySelector('#people'), x = l.firstChild.cloneNode(true); x.textContent = 'mine'; l.append(x);`,
			next:   markup(people(name, "ann", "bob")),
			reload: "the page has changed the list the edit touches in ul#people",
			want:   map[string]string{texts("#people li"): "ann,bob"},
		},
		{
			name:   "an edit to every row of a list the page added to",
			first:  markup(people(name, "ann", "bob")),
			script: `const l = document.querySelector('#people'); l.append(l.firstChild.cloneNode(true));`,
			next:   markup(people(withLink, "ann", "bob")),
			reload: "the page has changed the list the edit touches in ul#people",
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
func TestHotSwapClearsTextTypedForAnotherTarget(t *testing.T) {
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
		"a removed button":        {form("", `<button formaction="/t/7">Go</button>`), form("", "")},
		"a part with one request": {`<div data-cui-rpc="/t">` + field + `<input type="hidden" name="id" value="7"></div>`, `<div data-cui-rpc="/t">` + field + `<input type="hidden" name="id" value="8"></div>`},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(builds[0])
			s := newSwapSite(t, b)
			s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings+`document.querySelector('#nm').value = 'for seven'; document.querySelector('#c').checked = true; document.querySelector('#s').value = 'two'; document.querySelector('#note').value = 'kept'; undefined`))
			b.raw = fixed(builds[1])
			s.swapTo(b)
			s.wait(`window.__warned`)
			s.want(`window.__warned`, "[gofastr] cleared what you had typed, since an address or a hidden field of its form changed: nm, c, s")
			s.want(`[document.querySelector('#nm').value, document.querySelector('#c').checked, document.querySelector('#s').value, document.querySelector('#note').value].join()`, ",false,one,kept")
		})
	}
	t.Run("a reset that a module hears, and no word about a field left empty", func(t *testing.T) {
		b := firstBuild()
		b.raw = fixed(form(` action="/t/7"`, ""))
		s := newSwapSite(t, b)
		s.do("focus", chromedp.Evaluate[chromedp.Void](hearWarnings+`document.querySelector('#nm').focus(); document.querySelector('#f').addEventListener('reset', () => { window.__reset = true; })`))
		b.raw = fixed(form(` action="/t/8"`, ""))
		s.swapTo(b)
		s.want(`[document.activeElement.id, window.__reset, window.__warned].join()`, "nm,,")
		s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').value = 'for eight'; undefined`))
		b.raw = fixed(form(` action="/t/9"`, ""))
		s.swapTo(b)
		s.want(`[document.querySelector('#nm').value, window.__reset].join()`, ",true")
	})
	// A page's own token and a panel's are drawn for every render.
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
			s.swapTo(b)
			s.want(`document.querySelector('#nm').value`, want)
			s.do("type", chromedp.Evaluate[chromedp.Void](`document.querySelector('#nm').value = 'eight'; undefined`))
		}
	})
}

// hearWarnings keeps the last console warning in window.__warned.
const hearWarnings = `(() => { const warn = console.warn; console.warn = (...a) => { window.__warned = a.join(' '); warn(...a); }; })();`

func TestHotSwapSaysWhichTextItDropped(t *testing.T) {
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

// A server action's answer is not in the page's own render, so an edit to it
// cannot be compared. The console says the region is from the last build.
func TestHotSwapNamesARegionAServerActionFilled(t *testing.T) {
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
