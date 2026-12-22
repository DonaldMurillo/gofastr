package dev_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

const (
	saysDropped = "[gofastr] the edit replaced a field you had typed in: "
	saysCleared = "[gofastr] cleared what you had typed, since an address or a value that the server puts in its form changed: "
	saysOther   = "[gofastr] cleared what you had typed, since the part around it now shows something else: "
)

// typedCase is an edit to a page with something typed in it.
type typedCase struct {
	name, first, script, next string
	show, want, warned        string
}

const sent = `[...document.querySelectorAll('#zone form')].map((f) => new URLSearchParams(new FormData(f)).toString()).join(' ')`

func runTypedCases(t *testing.T, cases []typedCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(`<div id="zone">` + tc.first + `</div>`)
			s := newSwapSite(t, b)
			s.do("type", chromedp.Evaluate[chromedp.Void](`(() => { `+hearWarnings+tc.script+` })()`))
			b.raw = fixed(`<div id="zone">` + tc.next + `</div>`)
			s.swapTo(b)
			show := tc.show
			if show == "" {
				show = sent
			}
			s.want(show, tc.want)
			s.want(`window.__warned || ''`, tc.warned)
		})
	}
}

func fill(sel string, i int, v string) string {
	return fmt.Sprintf(`document.querySelectorAll(%q)[%d].value = %q;`, sel, i, v)
}

func tick(sel string) string { return fmt.Sprintf(`document.querySelector(%q).click();`, sel) }

func repeated(row func(string) string, names ...string) string {
	out := ""
	for _, n := range names {
		out += row(n)
	}
	return out
}

func replacer(tpl string) func(string) string {
	return func(n string) string { return strings.ReplaceAll(tpl, "%", n) }
}

// What was typed for one record goes with that record, or goes away.
func TestHotSwapKeepsTextWithItsRecord(t *testing.T) {
	people := map[string]string{"1": "ann", "2": "bob", "3": "cid", "4": "dee"}
	grid := func(attrs string, ids ...string) string {
		return `<form><table>` + repeated(func(id string) string {
			return `<tr` + attrs + `><td><input type="hidden" name="id" value="` + id + `"><input name="name" value="` + people[id] + `"></td><td><input name="qty"></td></tr>`
		}, ids...) + `</table></form>`
	}
	bobs := fill("[name=qty]", 1, "bobs")
	lines := func(items ...string) string {
		var rows [][]render.HTML
		for i, v := range items {
			rows = append(rows, []render.HTML{html.Input(html.InputConfig{Type: "text", Name: fmt.Sprintf("lines[%d].item", i), Value: v}), html.Input(html.InputConfig{Type: "text", Name: fmt.Sprintf("lines[%d].qty", i)})})
		}
		return `<form>` + string(ui.FormRepeater(ui.FormRepeaterConfig{Name: "lines", ID: "lines", Items: rows})) + `</form>`
	}
	rows := func(tpl string, names ...string) string { return repeated(replacer(tpl), names...) }
	const values = `[...document.querySelectorAll('#zone input, #zone textarea')].map((x) => x.value).join()`
	const pic = `<li><img alt="%" src="data:,"><input></li>`
	const said = `<div class="r"><input aria-label="Quantity for %" name="qty"></div>`
	const ago = `<li>% <time>@</time><textarea name="reply"></textarea></li>`
	const indexed = `<li>% <input name="q[@]"></li>`
	at := func(tpl string, vals ...string) string {
		for _, v := range vals {
			tpl = strings.Replace(tpl, "@", v, 1)
		}
		return tpl
	}
	runTypedCases(t, []typedCase{
		{name: "a grid in another order", first: grid("", "1", "2", "3", "4"), script: bobs, next: grid("", "4", "3", "2", "1"),
			want: "id=4&name=dee&qty=&id=3&name=cid&qty=&id=2&name=bob&qty=bobs&id=1&name=ann&qty="},
		{name: "a grid with another class and one row more", first: grid("", "1", "2"), script: bobs, next: grid(` class="r"`, "4", "1", "2"),
			want: "id=4&name=dee&qty=&id=1&name=ann&qty=&id=2&name=bob&qty=bobs"},
		{name: "another record in a grid", first: grid("", "1", "2"), script: bobs, next: grid("", "1", "4"),
			want: "id=1&name=ann&qty=&id=4&name=dee&qty=", warned: saysDropped + "qty"},
		{name: "a line inserted in a repeater", first: lines("bolts", "nuts"), script: fill(`[name="lines[1].qty"]`, 0, "12"), next: lines("anvils", "bolts", "nuts"),
			show: `[...document.querySelectorAll('#zone [name$=item], #zone [name$=qty]')].map((x) => x.value).join()`, want: "anvils,,bolts,,nuts,12"},
		{name: "another line in a repeater", first: lines("bolts", "nuts"), script: fill(`[name="lines[1].qty"]`, 0, "12"), next: lines("bolts", "paint"),
			show: `[...document.querySelectorAll('#zone [name$=item], #zone [name$=qty]')].map((x) => x.value).join()`, want: "bolts,,paint,", warned: saysDropped + "lines[1].qty"},
		{name: "names that are positions", first: at(rows(indexed, "ann", "bob"), "0", "1"), script: fill("#zone input", 1, "bobs"), next: at(rows(indexed, "ann", "dee"), "0", "1"),
			show: values, want: ",", warned: saysDropped + "q[1]"},
		{name: "rows told apart by a picture", first: rows(pic, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: rows(pic, "ann", "dee"),
			show: values, want: ",", warned: saysDropped + "input"},
		{name: "rows told apart by an id", first: rows(`<li id="%"><input name="q"></li>`, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: rows(`<li id="%"><input name="q"></li>`, "ann", "dee"),
			show: values, want: ",", warned: saysDropped + "q"},
		{name: "fields told apart by their label", first: rows(said, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: rows(said, "ann", "dee"),
			show: values, want: ",", warned: saysDropped + "qty"},
		{name: "cards of another class each", first: `<div class="card new">ann <input name="q"></div><div class="card">bob <input name="q"></div>`, script: fill("#zone input", 0, "anns"),
			next: `<div class="card new">dee <input name="q"></div><div class="card">bob <input name="q"></div>`, show: values, want: ",", warned: saysDropped + "q"},
		{name: "a card built unlike the others", first: `<div class="card"><p>ann</p><i></i><input name="q"></div><div class="card"><p>bob</p><input name="q"></div>`, script: fill("#zone input", 0, "anns"),
			next: `<div class="card"><p>dee</p><i></i><input name="q"></div><div class="card"><p>bob</p><input name="q"></div>`, show: values, want: ",", warned: saysOther + "q"},
		{name: "rows told apart by the text of a label", first: rows(`<div class="r"><label>% <input name="q"></label></div>`, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: rows(`<div class="r"><label>% <input name="q"></label></div>`, "ann", "dee"),
			show: values, want: ",", warned: saysDropped + "q"},
		{name: "a card built unlike the others, and a new one like it", first: `<div class="card"><p>ann</p><i></i><input name="q"></div><div class="card"><p>bob</p><input name="q"></div>`, script: fill("#zone input", 0, "anns"),
			next: `<div class="card"><p>dee</p><i></i><input name="q"></div><div class="card"><p>ann</p><i></i><input name="q"><b>new</b></div><div class="card"><p>bob</p><input name="q"></div>`, show: values, want: ",anns,"},
		{name: "a time that went on", first: at(rows(ago, "ann", "bob"), "2 min ago", "5 min ago"), script: fill("textarea", 1, "hi bob"), next: at(rows(ago, "ann", "bob"), "3 min ago", "6 min ago"),
			show: values, want: ",hi bob"},
		{name: "a time that went on, before the name", first: at(rows(`<li>@<b>%</b><input name="q"></li>`, "ann", "bob"), "2 min ago", "5 min ago"), script: fill("#zone input", 1, "bobs"), next: at(rows(`<li>@<b>%</b><input name="q"></li>`, "ann", "bob"), "3 min ago", "6 min ago"),
			show: values, want: ",bobs"},
		{name: "another word for a button that not every row has", first: `<li>you <input name="q"></li>` + rows(`<li>% <button type="button">Delete</button><input name="q"></li>`, "bob", "cid"), script: fill("#zone input", 1, "bobs"),
			next: `<li>you <input name="q"></li>` + rows(`<li>% <button type="button">Remove</button><input name="q"></li>`, "bob", "cid"), show: values, want: ",bobs,"},
		{name: "another heading for an article alone", first: `<article><h2>Contact us</h2><input name="nm"></article>`, script: fill("#zone input", 0, "Ann"), next: `<article><h2>Get in touch</h2><input name="nm"></article>`,
			show: values, want: "Ann"},
		{name: "another heading for a box beside a part of another kind", first: `<div class="intro">Hi <a href="/">Home</a></div><div class="box"><p>Contact us</p><input></div>`, script: fill("#zone input", 0, "Ann"),
			next: `<div class="intro">Hi <a href="/">Home</a></div><div class="box"><p>Get in touch</p><input></div>`, show: values, want: "Ann"},
		{name: "another name for a record with the same hidden id", first: `<ul><li>Ann <input type="hidden" name="id" value="ann"><input name="q"></li><li>Bob <input type="hidden" name="id" value="bob"><input name="q"></li></ul>`, script: fill("[name=q]", 1, "bobs"),
			next: `<ul><li>Ann <input type="hidden" name="id" value="ann"><input name="q"></li><li>Robert <input type="hidden" name="id" value="bob"><input name="q"></li></ul>`, show: values, want: "ann,,bob,bobs"},
		{name: "a field that moved to another record", first: `<ul><li>ann <a href="/a">Open</a><input name="q"></li><li>bob <a href="/b">Open</a></li></ul>`, script: fill("#zone input", 0, "anns"),
			next: `<ul><li>ann <a href="/a">Open</a></li><li>bob <a href="/b">Open</a><input name="q"></li></ul>`, show: values, want: "", warned: saysDropped + "q"},
		{name: "another number in the heading", first: `<h2>Ticket 12</h2><p>x</p><form><textarea name="reply"></textarea></form>`, script: fill("textarea", 0, "for 12"), next: `<h2>Ticket 13</h2><p>x</p><form><textarea name="reply"></textarea></form>`,
			want: "reply=", warned: saysOther + "reply"},
		{name: "another number in another heading", first: `<h2>Step 1</h2><p>x</p><h2>Contact</h2><form><textarea name="reply"></textarea></form><h2>Step 2</h2>`, script: fill("textarea", 0, "hello"),
			next: `<h2>Step 2</h2><p>x</p><h2>Contact</h2><form><textarea name="reply"></textarea></form><h2>Step 3</h2>`, want: "reply=hello"},
		{name: "another label for a field with only an id", first: `<p><label for="a">Note</label><input id="a"></p><p><label for="b">More</label><input id="b"></p>`, script: fill("#zone input", 0, "Ann"),
			next: `<p><label for="a">Notes</label><input id="a"></p><p><label for="b">More</label><input id="b"></p>`, show: values, want: "Ann,"},
		{name: "a new address of the same record", first: rows(`<li>% <a href="/edit/%">Edit</a><input name="q"></li>`, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: rows(`<li>% <a href="/people/%">Edit</a><input name="q"></li>`, "ann", "bob"),
			show: values, want: ",bobs"},
		{name: "another record with the same state", first: `<ul><li>due <a href="/edit/ann">ann</a><input name="q"></li><li>paid <a href="/edit/bob">bob</a><input name="q"></li></ul>`, script: fill("#zone input", 1, "bobs"),
			next: `<ul><li>due <a href="/edit/ann">ann</a><input name="q"></li><li>paid <a href="/edit/dee">dee</a><input name="q"></li></ul>`, show: values, want: ",", warned: saysDropped + "q"},
		{name: "the open details of a record", first: rows(`<li>% <details><summary>More</summary>x</details></li>`, "ann", "bob", "cid"), script: `document.querySelectorAll('details')[1].open = true;`, next: rows(`<li class="r">% <details><summary>More</summary>x</details></li>`, "dee", "cid", "bob"),
			show: `[...document.querySelectorAll('#zone li')].filter((l) => l.querySelector('details').open).map((l) => l.firstChild.data.trim()).join()`, want: "bob"},
	})
}

// A field the edit turns into another field does not keep the text.
func TestHotSwapKeepsTextInItsField(t *testing.T) {
	const checked = `[...document.querySelectorAll('#zone :checked')].map((x) => x.value).join()`
	const labels = `[...document.querySelectorAll('#zone input')].map((x) => (x.getAttribute('aria-label') || x.placeholder) + '=' + x.value).join()`
	radio := func(v, more string) string {
		return `<label><input type="radio" name="plan" value="` + v + `"` + more + `></label>`
	}
	pick := func(opts ...string) string {
		return `<select name="who">` + repeated(func(o string) string {
			return `<option value="` + o + `">` + map[string]string{"1": "ann", "2": "bob", "3": "cid", "4": "dee"}[o] + `</option>`
		}, opts...) + `</select>`
	}
	form := func(s string) string { return `<form>` + s + `</form>` }
	const priceQty = `<tr><td>ann</td><td><input aria-label="Price"></td><td><input aria-label="Qty"></td></tr>`
	const qtyPrice = `<tr><td>ann</td><td class="n"><input aria-label="Qty"></td><td class="n"><input aria-label="Price"></td></tr>`
	const file = `const d = new DataTransfer(); d.items.add(new File(['x'], 'cv.txt')); document.querySelector('[type=file]').files = d.files;`
	const chosen = `document.querySelector('[type=file]').files.length`
	runTypedCases(t, []typedCase{
		{name: "a chosen option that became another", first: form(pick("1", "2")), script: fill("select", 0, "2"), next: form(pick("1", "4")), want: "who=1", warned: saysDropped + "who"},
		{name: "a chosen option with another label", first: form(pick("1", "2")), script: fill("select", 0, "2"), next: strings.Replace(form(pick("1", "2")), "bob", "Bob", 1), want: "who=2"},
		{name: "one of two chosen options that went", first: form(strings.Replace(pick("1", "2", "3"), "<select", "<select multiple", 1)), script: `for (const i of [0, 1]) document.querySelector('select').options[i].selected = true;`,
			next: form(strings.Replace(pick("1", "3"), "<select", "<select multiple", 1)), want: "who=1", warned: saysDropped + "who"},
		{name: "a ticked box that became another", first: `<input type="checkbox" name="perm" value="read">`, script: tick("[value=read]"), next: `<input type="checkbox" name="perm" value="delete">`, show: checked, want: "", warned: saysOther + "perm"},
		{name: "ticked boxes in another order", first: form(`<input type="checkbox" name="p" value="read"><input type="checkbox" name="p" value="delete">`), script: tick("[value=read]"),
			next: `<div>` + form(`<input type="checkbox" name="p" value="delete"><input type="checkbox" name="p" value="read">`) + `</div>`, show: checked, want: "read"},
		{name: "another default choice", first: form(radio("a", " checked") + radio("b", "") + radio("c", "")), script: tick("[value=b]"), next: form(radio("a", "") + radio("b", "") + radio("c", " checked")), show: checked, want: "b"},
		{name: "a new default choice", first: form(radio("a", "") + radio("b", "")), script: tick("[value=b]"), next: form(radio("z", " checked") + radio("a", "") + radio("b", "")), show: checked, want: "b"},
		{name: "columns in another order", first: `<table>` + priceQty + `</table>`, script: fill("[aria-label=Price]", 0, "9"), next: `<table>` + qtyPrice + `</table>`, show: labels, want: "Qty=,Price=9"},
		{name: "fields wrapped in another order", first: `<div><input placeholder="First"><input placeholder="Last"></div>`, script: fill("[placeholder=First]", 0, "Ann"), next: `<section><input placeholder="Last"><input placeholder="First"></section>`, show: labels, want: "Last=,First=Ann"},
		{name: "fields in another order", first: `<input placeholder="First"><input placeholder="Last">`, script: fill("[placeholder=First]", 0, "Ann") + fill("[placeholder=Last]", 0, "Lee"), next: `<input class="w" placeholder="Last"><input class="w" placeholder="First">`, show: labels, want: "Last=Lee,First=Ann"},
		{name: "a label that another field had", first: `<div><input id="x" aria-label="Price"><input id="y" aria-label="Qty"></div>`, script: fill("#x", 0, "9"), next: `<div><input id="x" aria-label="Qty"><input id="y" aria-label="Price"></div>`, show: labels, want: "Qty=,Price=", warned: saysOther + "x"},
		{name: "another placeholder", first: `<input name="q" placeholder="Find">`, script: fill("[name=q]", 0, "ann"), next: `<input name="q" placeholder="Search">`, show: labels, want: "Search=ann"},
		{name: "another label for a wrapped field", first: `<p><input name="n" aria-label="Name"></p>`, script: fill("[name=n]", 0, "Ann"), next: `<div><p><input name="n" aria-label="Full name"></p></div>`, show: labels, want: "Full name=Ann"},
		{name: "a password that became a name", first: form(`<input type="password" name="pw">`), script: fill("[name=pw]", 0, "hunter2"), next: form(`<input name="nick">`), want: "nick=", warned: saysDropped + "pw"},
		{name: "a password that everyone could read", first: form(`<input type="password" name="pw">`), script: fill("[name=pw]", 0, "hunter2"), next: form(`<input name="pw">`), want: "pw=", warned: saysDropped + "pw"},
		{name: "a text field that became a box", first: form(`<input name="q">`), script: fill("[name=q]", 0, "typed"), next: form(`<input type="checkbox" name="q">`), show: `document.querySelector('[name=q]').outerHTML`, want: `<input type="checkbox" name="q">`, warned: saysDropped + "q"},
		{name: "a text field that became an address", first: form(`<input name="q">`), script: fill("[name=q]", 0, "a@b.c"), next: form(`<input type="email" name="q">`), want: "q=a%40b.c"},
		{name: "another value from the server", first: form(`<input name="email" value="bob@x">`), script: fill("[name=email]", 0, "bobby@x"), next: form(`<input name="email" value="dee@x">`), want: "email=dee%40x", warned: saysCleared + "email"},
		{name: "another value from the server in a wrapped form", first: form(`<textarea name="bio">bob</textarea>`), script: fill("[name=bio]", 0, "bobby"), next: `<div>` + form(`<textarea name="bio">dee</textarea>`) + `</div>`, want: "bio=dee", warned: saysCleared + "bio"},
		{name: "a slider nobody moved", first: form(`<input type="range" name="vol">`), next: `<div>` + form(`<input type="range" name="vol" value="20">`) + `</div>`, want: "vol=20"},
		{name: "a slider nobody moved in a form with another address", first: `<form action="/a"><input type="range" name="vol"><input type="color" name="c"></form>`, next: `<form action="/b"><input type="range" name="vol"><input type="color" name="c"></form>`, want: "vol=50&c=%23000000"},
		{name: "a picked file", first: form(`<input type="file" name="cv">`), script: file, next: `<div>` + form(`<input type="file" name="cv">`) + `</div>`, show: chosen, want: "1"},
		{name: "a button's value", first: form(`<textarea name="body"></textarea><button name="to" value="7">Reply</button>`), script: fill("textarea", 0, "for 7"), next: form(`<textarea name="body"></textarea><button name="to" value="8">Reply</button>`), want: "body=", warned: saysCleared + "body"},
		{name: "a picked file and a button's value", first: form(`<input type="file" name="cv"><button name="to" value="7">Send</button>`), script: file, next: form(`<input type="file" name="cv"><button name="to" value="8">Send</button>`), show: chosen, want: "0", warned: saysCleared + "cv"},
		{name: "a field nobody can type in", first: form(`<input name="id" value="7" readonly><textarea name="body"></textarea>`), script: fill("textarea", 0, "for 7"), next: form(`<input name="id" value="8" readonly><textarea name="body"></textarea>`), want: "id=8&body=", warned: saysCleared + "body"},
		{name: "a hidden field outside the form", first: `<form id="f"><textarea name="body"></textarea></form><input type="hidden" form="f" name="id" value="7">`, script: fill("textarea", 0, "for 7"), next: `<form id="f"><textarea name="body"></textarea></form><input type="hidden" form="f" name="id" value="8">`, want: "body=&id=8", warned: saysCleared + "body"},
		{name: "a field that moved to another form", first: `<form id="a" action="/a"></form><form id="b" action="/b"></form><input name="memo" form="a"><input name="other" form="b">`, script: fill("[name=memo]", 0, "m") + fill("[name=other]", 0, "o"),
			next: `<form id="a" action="/a"></form><form id="b" action="/b"></form><input name="memo" form="b"><input name="other" form="b">`, want: " memo=&other=o", warned: saysCleared + "memo"},
	})
	t.Run("half a number", func(t *testing.T) {
		b := firstBuild()
		b.raw = fixed(`<form><input type="number" id="n" name="n"></form>`)
		s := newSwapSite(t, b)
		s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings), chromedp.Focus(chromedp.CSS("#n")), chromedp.KeyEvent("1e"))
		s.want(`document.querySelector('#n').validity.badInput`, "true")
		b.raw = fixed(`<div><form><input type="number" id="n" name="n"></form></div>`)
		s.swapTo(b)
		s.want(`window.__warned || ''`, saysDropped+"n")
	})
	t.Run("values that every render draws anew", func(t *testing.T) {
		var renders atomic.Int64
		form := func(class string) func() string {
			return func() string {
				n := renders.Add(1)
				return fmt.Sprintf(`<form id="zone"%s><input name="at" value="time %d" readonly><input name="ref" value="ref %d"><textarea name="body"></textarea></form>`, class, n, n)
			}
		}
		b := firstBuild()
		b.raw = form("")
		s := newSwapSite(t, b)
		s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings+fill("[name=ref]", 0, "mine")+fill("textarea", 0, "hello")))
		b.raw = form(` class="wide"`)
		s.swapTo(b)
		s.want(`['ref', 'body'].map((n) => document.querySelector('#zone').elements[n].value).join()`, "mine,hello")
		s.want(`window.__warned || ''`, "")
	})
	t.Run("a form a poll brought", func(t *testing.T) {
		reply := func(to string) string {
			return `<form><input type="hidden" name="to" value="` + to + `"><textarea name="body"></textarea></form>`
		}
		region := func(to string) func() string {
			return fixed(`<div id="zone" data-cui-poll="60s" data-cui-poll-src="/feed">` + reply(to) + `</div>`)
		}
		b := firstBuild()
		b.raw = region("7")
		s := newSwapSite(t, b)
		s.do("poll and type", chromedp.Evaluate[chromedp.Void](hearWarnings+fmt.Sprintf(`document.querySelector('#zone').innerHTML = %q;`, reply("8"))+fill("textarea", 0, "for 8")))
		b.raw = region("9")
		s.swapTo(b)
		s.want(sent, "to=9&body=")
		s.want(`window.__warned || ''`, saysCleared+"body")
	})
}

// A script of the page may have tied a row to its record when it loaded.
func TestHotSwapDrawsAnotherRecordAnew(t *testing.T) {
	const js = `window.__extra = 1; window.__log = []; for (const b of document.querySelectorAll('.del')) { const id = b.closest('li').dataset.id; b.addEventListener('click', () => window.__log.push(id)); }`
	const clicks = `(() => { window.__log = []; return [...document.querySelectorAll('#zone li')].map((l) => { const n = window.__log.length; l.querySelector('.del').click(); return l.querySelector('span').textContent + ':' + (window.__log[n] || ''); }).join(); })()`
	list := func(more string, names ...string) func() string {
		return fixed(`<ul id="zone">` + repeated(replacer(`<li data-id="%"><span>%</span><button type="button" class="del">Delete</button>`+more+`</li>`), names...) + `</ul>`)
	}
	for name, tc := range map[string]struct {
		next func() string
		want string
	}{
		"other rows":       {list("<i>new</i>", "bob", "cid"), "bob:bob,cid:"},
		"one other record": {list("", "ann", "dee"), "ann:ann,dee:"},
		"an edit to each":  {list("<i>new</i>", "ann", "bob"), "ann:ann,bob:bob"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.js, b.raw = js, list("", "ann", "bob")
			s := newSwapSite(t, b)
			b.raw = tc.next
			s.swapTo(b)
			s.want(clicks, tc.want)
		})
	}
}

// Two renders of one build tell what every render draws anew from data that changed.
func TestHotSwapTellsAChangeFromAnotherRender(t *testing.T) {
	const card = `document.querySelector('.card').innerHTML`
	in := func(n int, vals ...string) func() string {
		i := -1
		return func() string { i++; return vals[min(i, n)%len(vals)] }
	}
	invoice := func(key, id, more string) string {
		return strings.NewReplacer("KEY", key, "NUM", id).Replace(`<section class="card" id="KEY"><h2>New</h2>` + more + `</section>`)
	}
	product := func(n, room, more string) string {
		return `<section class="card"><h2>` + n + `</h2><img alt="" src="/` + room + `.png">` + more + `</section>`
	}
	const void = `<a href="/void/NUM">Void</a>`
	const differ = "two renders of the last build differ in"
	face := func(n, more string) string {
		return `<section class="card"><i style="background-image:url(/face/` + n + `.png)"></i>` + more + `</section>`
	}
	runSwapCases(t, []swapCase{
		{name: "a record known by a key with a number", first: func(b *swapBuild) { b.raw = in(1, invoice("INV-41", "41", ""), invoice("INV-42", "42", "")) }, next: markup(invoice("INV-42", "42", void)), reload: differ},
		{name: "a record known by a number", first: func(b *swapBuild) {
			b.raw = in(9, invoice("41", "41", ""), invoice("42", "42", ""), invoice("43", "43", ""))
		}, next: markup(invoice("42", "42", void)), reload: differ},
		{name: "a record known by an id that its heading repeats", first: func(b *swapBuild) {
			b.raw = in(1, invoice("order-12", "12", "<b>order-12</b>"), invoice("order-13", "13", "<b>order-13</b>"))
		}, next: markup(invoice("order-13", "13", "<b>order-13</b>"+void)), reload: differ},
		{name: "a record known by a name in its id", first: func(b *swapBuild) { b.raw = in(1, invoice("user-ann", "", ""), invoice("user-yan", "", "")) }, next: markup(invoice("user-yan", "yan", void)), reload: differ},
		{name: "a record known by its picture", first: func(b *swapBuild) { b.raw = in(1, face("ann", ""), face("bob", "")) }, next: markup(face("bob", `<a href="/delete/bob">x</a>`)), reload: differ},
		{name: "a random record", first: func(b *swapBuild) {
			b.raw = in(9, product("lamp", "home", ""), product("chair", "kitchen", ""), product("rug", "hall", ""))
		},
			next: markup(product("chair", "kitchen", `<a href="/buy/chair">Buy</a>`)), want: map[string]string{card: `<h2>chair</h2><img alt="" src="/kitchen.png"><a href="/buy/chair">Buy</a>`}},
		{name: "an id every render counts", first: func(b *swapBuild) {
			b.raw = in(9, invoice("tip-1", "", ""), invoice("tip-2", "", ""), invoice("tip-3", "", ""))
		},
			next: markup(invoice("tip-9", "", "<b>x</b>")), want: map[string]string{card: "<h2>New</h2><b>x</b>"}},
	})
}

// An id that every render repeats may look like the ones a render counts.
func TestHotSwapChangesAnIDBesideOnesThatCount(t *testing.T) {
	var renders atomic.Int64
	page := func(id string) func(*swapBuild) {
		return func(b *swapBuild) {
			b.raw = func() string {
				return fmt.Sprintf(`<i id="tip-%d">x</i><p class="card" id="%s">y</p>`, renders.Add(1), id)
			}
		}
	}
	runSwapCases(t, []swapCase{{name: "tip-900", first: page("tip-900"), next: page("tip-901"), want: map[string]string{`document.querySelector('.card').id`: "tip-901"}}})
}

// The third render, a second after the load, may come from the next build.
func TestHotSwapRightAfterTheLoadOfAClock(t *testing.T) {
	var ticks atomic.Int64
	b := firstBuild()
	b.raw = func() string { return fmt.Sprintf(`<p>It is second %d</p>`, ticks.Add(1)) }
	s := newSwapSite(t, b)
	s.do("load it again", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")), chromedp.Evaluate[chromedp.Void](`window.__kept = true`), chromedp.Sleep(400*time.Millisecond))
	s.want(`window.__gofastrLiveReload.ready`, "false")
	b.greeting = "edited"
	s.swapTo(b)
	s.want(`document.querySelector('#greeting').textContent`, "edited")
}

// The page after a swap is the page a load would show.
func TestHotSwapShowsWhatALoadWould(t *testing.T) {
	const inner = `document.querySelector('#zone').innerHTML`
	zone := func(s string) func(*swapBuild) { return markup(`<div id="zone">` + s + `</div>`) }
	polled := func(s string) func(*swapBuild) {
		return markup(`<div id="zone" data-cui-poll="60s" data-cui-poll-src="/feed">` + s + `</div>`)
	}
	const ann, yan = `<h2 id="who">ann</h2><p id="does"></p>`, `const h = document.createElement('h2'); h.textContent = 'yan'; document.querySelector('#who').replaceWith(h);`
	runSwapCases(t, []swapCase{
		{name: "markup that the edit escapes", first: zone(`<p><b>Hi</b></p>`), next: zone(`<p>&lt;b&gt;Hi&lt;/b&gt;</p>`), want: map[string]string{inner: `<p>&lt;b&gt;Hi&lt;/b&gt;</p>`}},
		{name: "text that the edit turns into markup", first: zone(`<p>&lt;b&gt;Hi&lt;/b&gt;</p>`), next: zone(`<p><b>Hi</b></p>`), want: map[string]string{inner: `<p><b>Hi</b></p>`}},
		{name: "an edit beside a noscript", first: zone(`<noscript><p>Turn on scripts</p></noscript><i>x</i>`), next: zone(`<noscript><p>Turn on scripts</p></noscript><i>y</i>`), want: map[string]string{texts("#zone i"): "y"}},
		{name: "the source of a video", first: zone(`<video><source src="/a.mp4"></video>`), next: zone(`<video><source src="/b.mp4"></video>`), want: map[string]string{`document.querySelector('video').currentSrc.split('/').pop()`: "b.mp4"}},
		{name: "a row the page hid, wired differently", first: zone(`<ul><li data-cui-rpc="/a/1">ann</li></ul>`), script: `document.querySelector('#zone li').hidden = true;`, next: zone(`<ul><li data-cui-rpc="/b/1">ann</li></ul>`), want: map[string]string{`document.querySelector('#zone li').hidden + document.querySelector('#zone li').getAttribute('data-cui-rpc')`: "true/b/1"}},
		{name: "a heading the page replaced outside main", first: func(b *swapBuild) { b.head = ann }, script: yan, next: func(b *swapBuild) { b.head = strings.Replace(ann, "</p>", `<a href="/delete/ann">x</a></p>`, 1) }, reload: "the page has changed body"},
		{name: "a picture the page moved to another slot", first: zone(`<p><img alt="ann"></p><p id="two"></p>`), script: `document.querySelector('#two').append(document.querySelector('#zone img'));`, next: zone(`<p><img alt="ann"><a href="/delete/ann">x</a></p><p id="two"></p>`), reload: "the page has changed p"},
		{name: "a picture the page moved, an edit where it went", first: zone(`<p><img alt="ann"></p><p id="two"></p>`), script: `document.querySelector('#two').append(document.querySelector('#zone img'));`, next: zone(`<p><img alt="ann"></p><p id="two"><a href="/invite">+</a></p>`), reload: "the page has changed p"},
		{name: "a poster the page changed", first: zone(`<video poster="data:,ann"></video><p></p>`), script: `document.querySelector('video').poster = 'data:,yan';`, next: zone(`<video poster="data:,ann"></video><p><a href="/delete/ann">x</a></p>`), reload: "the page has changed video"},
		{name: "a picture the page changed by its srcset", first: zone(`<img alt="" srcset="data:,ann 1x"><p></p>`), script: `document.querySelector('#zone img').srcset = 'data:,yan 1x';`, next: zone(`<img alt="" srcset="data:,ann 1x"><p><a href="/delete/ann">x</a></p>`), reload: "the page has changed img"},
		{name: "an object the page changed", first: zone(`<object data="data:,ann"></object><p></p>`), script: `document.querySelector('object').data = 'data:,yan';`, next: zone(`<object data="data:,ann"></object><p><a href="/delete/ann">x</a></p>`), reload: "the page has changed object"},
		{name: "an open dialog in a region that polled", first: polled(`<p>1</p><dialog>Sure?</dialog>`), script: `document.querySelector('#zone p').textContent = '2'; document.querySelector('#zone dialog').showModal();`, next: polled(`<p>1!</p><dialog>Sure?</dialog>`), reload: "an open dialog or popover is inside what the edit replaces"},
		{name: "an edit beside what the user wrote", first: zone(`<div contenteditable></div><i>x</i>`), script: `document.querySelector('[contenteditable]').textContent = 'a note';`, next: zone(`<div contenteditable></div><i>y</i>`), want: map[string]string{texts("#zone > *"): "a note,y"}},
	})

	t.Run("a poll that had ended", func(t *testing.T) {
		job := func(word string) func() string {
			return fixed(`<div id="zone" data-cui-poll="5s" data-cui-poll-src="/job"><p>` + word + `</p></div>`)
		}
		b := firstBuild()
		b.raw = job("Loading")
		b.mount = func(rt *router.Router) {
			rt.Get("/job", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("X-Gofastr-Poll-Stop", "1")
				_, _ = fmt.Fprint(w, `<p>ready</p>`)
			}))
		}
		s := newSwapSite(t, b)
		s.wait(texts("#zone") + ` === 'ready'`)
		b.raw = job("Please wait")
		s.swapTo(b)
		s.wait(texts("#zone") + ` === 'ready'`)
	})
}

func TestHotSwapKeepsTheOpenTab(t *testing.T) {
	tabs := func(names ...string) func(*swapBuild) {
		items := make([]ui.TabItem, len(names))
		for i, n := range names {
			items[i] = ui.TabItem{Label: n, Content: render.Raw(`<p class="pane">pane ` + n + `</p>`)}
		}
		return markup(string(ui.Tabs(ui.TabsConfig{SignalName: "tabs", ID: "tt", Tabs: items})))
	}
	const shown = `[...document.querySelectorAll('.pane')].filter((x) => x.checkVisibility()).map((x) => x.textContent).join()`
	const openB = `[...document.querySelectorAll('[role=tab]')].find((x) => x.textContent === 'B').click();`
	runSwapCases(t, []swapCase{
		{name: "a tab before it", first: tabs("A", "B"), script: openB, next: tabs("A", "X", "B"), want: map[string]string{shown: "pane B"}},
		{name: "a tab before it goes", first: tabs("X", "A", "B", "C"), script: openB, next: tabs("A", "B", "C"), want: map[string]string{shown: "pane B"}},
		{name: "it goes", first: tabs("A", "B"), script: openB, next: tabs("A"), want: map[string]string{shown: "pane A"}},
		{name: "it gets another label", first: tabs("A", "B"), script: openB, next: tabs("A", "Bee"), want: map[string]string{shown: "pane Bee"}},
	})
}

// What a component shows of the user's own input is no reason to reload.
func TestHotSwapBesideAComponentInUse(t *testing.T) {
	const pickFile = `const d = new DataTransfer(); d.items.add(new File(['x'], 'cv.png', { type: 'image/png' })); const f = document.querySelector('[type=file]'); f.files = d.files; f.dispatchEvent(new Event('change', { bubbles: true }));`
	for name, tc := range map[string]struct {
		el                  render.HTML
		script, ready, want string
	}{
		"a picked file":  {ui.FileUpload(ui.FileUploadConfig{Name: "cv", Label: "CV"}), pickFile, `document.querySelector('[data-hui-drop-list] li')`, `document.querySelector('[type=file]').files.length + document.querySelector('[data-hui-drop-list]').textContent`},
		"a dropped file": {ui.FileDropzone(ui.FileDropzoneConfig{Name: "cv", Label: "CV"}), pickFile, `document.querySelector('[data-hui-drop-list] li')`, `document.querySelector('[type=file]').files.length + document.querySelector('[data-hui-drop-list]').textContent`},
		"a password that shows": {ui.PasswordInput(ui.PasswordInputConfig{Name: "pw", ID: "pw"}), `document.querySelector('[name=pw]').value = 'x'; document.querySelector('[data-hui-reveal]').click();`, `document.querySelector('[name=pw]').type === 'text'`,
			`document.querySelector('[name=pw]').value + document.querySelector('[name=pw]').type`},
		"a new tag": {ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags"}), `const i = document.querySelector('[data-hui-tag-input-field]'); i.focus(); i.value = 'red'; i.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));`,
			`document.querySelector('[data-hui-tag-input-list] li')`, `document.querySelector('[data-hui-tag-input-list]').textContent`},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(string(tc.el) + `<i id="old">x</i>`)
			s := newSwapSite(t, b)
			s.do("wait for the module", chromedp.Sleep(700*time.Millisecond))
			s.do("use it", chromedp.Evaluate[chromedp.Void](`(() => { `+tc.script+` })()`))
			s.wait(tc.ready)
			was := s.eval(tc.want)
			b.raw = fixed(string(tc.el) + `<i id="old">y</i>`)
			s.swapTo(b)
			s.want(texts("#old"), "y")
			s.want(tc.want, was)
		})
	}
}
