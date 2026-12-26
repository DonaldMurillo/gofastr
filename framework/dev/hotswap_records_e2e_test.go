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
	newTarget   = ", and the edit changes what its form sends, or where"
	newValue    = ", and the server now puts another value there"
	newAbout    = ", and the page around it is about something else now"
	newField    = ", and it is another field now"
)

// typedCase is an edit to a page with something typed in it.
type typedCase struct {
	name, first, script, next string
	show, want, warned        string
	reload                    string // the reason of a full reload, empty for a swap
}

const sent = `[...document.querySelectorAll('#zone form')].map((f) => new URLSearchParams(new FormData(f)).toString()).join(' ')`

func runTypedCases(t *testing.T, cases []typedCase) {
	t.Helper()
	devEnv(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := firstBuild()
			b.raw = fixed(`<div id="zone">` + tc.first + `</div>`)
			s := newSwapSite(t, b)
			s.do("type", chromedp.Evaluate[chromedp.Void](`(() => { `+hearWarnings+tc.script+` })()`))
			b.raw = fixed(`<div id="zone">` + tc.next + `</div>`)
			if tc.reload == "" {
				s.swapTo(b)
			} else {
				s.reloadTo(b, "you had typed in "+tc.reload)
			}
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
	t.Parallel()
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
			show: `[...document.querySelectorAll('#zone [name$=item], #zone [name$=qty]')].map((x) => x.value).join()`, want: "anvils,,bolts,,nuts,", warned: saysDropped + "lines[1].qty"},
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
			next: `<div class="card"><p>dee</p><i></i><input name="q"></div><div class="card"><p>bob</p><input name="q"></div>`, show: values, want: ",", warned: saysDropped + "q"},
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
			next: `<ul><li>Ann <input type="hidden" name="id" value="ann"><input name="q"></li><li>Robert <input type="hidden" name="id" value="bob"><input name="q"></li></ul>`, show: values, want: "ann,,bob,", warned: saysDropped + "q"},
		{name: "a field that moved to another record", first: `<ul><li>ann <a href="/a">Open</a><input name="q"></li><li>bob <a href="/b">Open</a></li></ul>`, script: fill("#zone input", 0, "anns"),
			next: `<ul><li>ann <a href="/a">Open</a></li><li>bob <a href="/b">Open</a><input name="q"></li></ul>`, show: values, want: "", warned: saysDropped + "q"},
		{name: "another number in the heading", first: `<h2>Ticket 12</h2><p>x</p><form><textarea name="reply"></textarea></form>`, script: fill("textarea", 0, "for 12"), next: `<h2>Ticket 13</h2><p>x</p><form><textarea name="reply"></textarea></form>`,
			want: "reply=", reload: "reply" + newAbout},
		{name: "another number in another section", first: `<h2>Step 1</h2><p>x</p><h2>Contact</h2><form><textarea name="reply"></textarea></form><h2>Step 2</h2>`, script: fill("textarea", 0, "hello"),
			next: `<h2>Step 2</h2><p>x</p><h2>Contact</h2><form><textarea name="reply"></textarea></form><h2>Step 3</h2>`, want: "reply=hello"},
		{name: "another label for a field with only an id", first: `<p><label for="a">Note</label><input id="a"></p><p><label for="b">More</label><input id="b"></p>`, script: fill("#zone input", 0, "Ann"),
			next: `<p><label for="a">Notes</label><input id="a"></p><p><label for="b">More</label><input id="b"></p>`, show: values, want: "Ann,"},
		{name: "a new address of the same record", first: rows(`<li>% <a href="/edit/%">Edit</a><input name="q"></li>`, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: rows(`<li>% <a href="/people/%">Edit</a><input name="q"></li>`, "ann", "bob"),
			show: values, want: ",bobs"},
		{name: "another record with the same state", first: `<ul><li>due <a href="/edit/ann">ann</a><input name="q"></li><li>paid <a href="/edit/bob">bob</a><input name="q"></li></ul>`, script: fill("#zone input", 1, "bobs"),
			next: `<ul><li>due <a href="/edit/ann">ann</a><input name="q"></li><li>paid <a href="/edit/dee">dee</a><input name="q"></li></ul>`, show: values, want: ",", warned: saysDropped + "q"},
		{name: "a name that is part of another", first: rows(`<li>% <input name="q"></li>`, "Lamp", "Lamp XL"), script: fill("#zone input", 0, "for the lamp"), next: rows(`<li>% <b>new</b><input name="q"></li>`, "Lamp XL", "Lamp"),
			show: values, want: ",for the lamp"},
		{name: "names that begin alike", first: rows(`<li>Ann % <input name="q"></li>`, "Lee", "Ray"), script: fill("#zone input", 1, "for ray"), next: rows(`<li>Ann % <input name="q"></li>`, "Lee", "Dee"),
			show: values, want: ",", warned: saysDropped + "q"},
		{name: "names that differ in a number", first: rows(`<li>Room % <input name="q"></li>`, "12", "13"), script: fill("#zone input", 1, "for 13"), next: rows(`<li>Room % <input name="q"></li>`, "12", "14"),
			show: values, want: ",", warned: saysDropped + "q"},
		{name: "a newer order of the same customer", first: rows(`<li>% <input name="q"></li>`, "#12 ann", "#11 bob"), script: fill("#zone input", 0, "for 12"), next: rows(`<li>% <b>x</b><input name="q"></li>`, "#13 ann", "#12 ann", "#11 bob"),
			show: values, want: ",for 12,"},
		{name: "a new record in the state of another", first: rows(`<li>% <input name="q"></li>`, "paid ann", "due bob"), script: fill("#zone input", 0, "for ann"), next: rows(`<li>% <b>x</b><input name="q"></li>`, "paid dee", "paid ann", "due bob"),
			show: values, want: ",for ann,"},
		{name: "fields that stand after their terms", first: `<dl>` + rows(`<dt>%</dt><dd><input name="q"></dd>`, "ann", "bob") + `</dl>`, script: fill("#zone input", 0, "anns"), next: `<dl>` + rows(`<dt>%</dt><dd><input name="q"></dd>`, "dee", "bob") + `</dl>`,
			show: values, want: ",", warned: saysDropped + "q"},
		{name: "two rows for each record", first: `<table>` + rows(`<tr><td>%</td></tr><tr><td><input name="q"></td></tr>`, "ann", "bob") + `</table>`, script: fill("#zone input", 0, "anns"), next: `<table>` + rows(`<tr><td>%</td></tr><tr><td><input name="q"></td></tr>`, "dee", "bob") + `</table>`,
			show: values, want: ",", warned: saysDropped + "q"},
		{name: "a term with two answers", first: `<dl><dt>ann</dt><dd>red</dd><dd>tall <input name="q"></dd><dt>bob</dt><dd>blue</dd><dd>short <input name="q"></dd></dl>`, script: fill("#zone input", 0, "anns"),
			next: `<dl><dt>dee</dt><dd>red</dd><dd>tall <input name="q"></dd><dt>bob</dt><dd>blue</dd><dd>short <input name="q"></dd></dl>`, show: values, want: ",", warned: saysDropped + "q"},
		{name: "a row that repeats a word of the one it belongs to", first: `<table>` + rows(`<tr><td>%</td><td>open</td></tr><tr><td>open <input name="q"></td></tr>`, "ann", "bob") + `</table>`, script: fill("#zone input", 0, "anns"),
			next: `<table>` + rows(`<tr><td>%</td><td>open</td></tr><tr><td>open <input name="q"></td></tr>`, "dee", "bob") + `</table>`, show: values, want: ",", warned: saysDropped + "q"},
		{name: "a time of day that went on", first: at(rows(ago, "ann", "bob"), "12:01", "12:02"), script: fill("textarea", 1, "hi bob"), next: at(rows(ago, "ann", "bob"), "12:05", "12:06"),
			show: values, want: ",hi bob"},
		{name: "another word in a bar beside cards", first: `<div class="bar">Find <input name="find"></div>` + rows(`<div class="card">% <input name="q"></div>`, "ann", "bob"), script: fill("#zone input", 0, "cid"),
			next: `<div class="bar">Search <input name="find"></div>` + rows(`<div class="card">% <input name="q"></div>`, "ann", "bob"), show: values, want: "cid,,"},
		{name: "a list that became a table", first: rows(`<li>% <input name="q"></li>`, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: `<table>` + rows(`<tr><td>%</td><td><input name="q"></td></tr>`, "bob", "ann") + `</table>`,
			show: values, want: "bobs,"},
		{name: "a field that went into a card", first: `<p>Note <input name="note"></p>`, script: fill("#zone input", 0, "hello"),
			next: `<div class="card">Note <input name="note"></div><div class="card">Mail <input name="mail"></div>`, show: values, want: "hello,"},
		{name: "a field that went into the card of a record", first: `<p>Note <input name="note"></p>`, script: fill("#zone input", 0, "hello"),
			next: `<div class="card">Note <b>dee</b><input name="note"></div><div class="card">Mail <input name="mail"></div>`, show: values, want: ",", warned: saysDropped + "note"},
		{name: "one more row with a number above a field", first: `<section><ul><li><h3>Order 12</h3></li><li><h3>Order 13</h3></li></ul></section><section><p>Reply <textarea name="reply"></textarea></p></section>`, script: fill("textarea", 0, "hello"),
			next: `<section><ul><li><h3>Order 12</h3></li><li><h3>Order 13</h3></li><li><h3>Order 14</h3></li></ul></section><section><p>Reply <textarea name="reply" class="wide"></textarea></p></section>`, show: values, want: "hello"},
		{name: "an attribute that went", first: `<div data-testid="reply"><textarea name="reply"></textarea></div>`, script: fill("textarea", 0, "hello"), next: `<div><textarea name="reply"></textarea></div>`, show: values, want: "hello"},
		{name: "a card with one more class", first: `<div class="top card">ann <input name="q"></div><div class="card">bob <input name="q"></div>`, script: fill("#zone input", 0, "anns"),
			next: `<div class="top card">dee <input name="q"></div><div class="card">bob <input name="q"></div>`, show: values, want: ",", warned: saysDropped + "q"},
		{name: "labels that changed places", first: `<form><label for="a">ann</label><input id="a" name="q"><label for="b">bob</label><input id="b" name="q"></form>`, script: fill("#zone input", 1, "bobs"),
			next: `<form><label for="a">bob</label><input id="a" name="q"><label for="b">ann</label><input id="b" name="q"></form>`, show: values, want: ",", reload: "q" + newField},
		{name: "another record in a card alone", first: `<div class="card" data-id="2"><h3>bob</h3><input name="q"></div>`, script: fill("#zone input", 0, "bobs"), next: `<div class="card" data-id="4"><h3>dee</h3><input name="q"></div>`,
			show: values, want: "", reload: "q" + newAbout},
		{name: "another number in a heading above the last one", first: `<h2>Ticket 12: Printer</h2><h3>Your reply</h3><form><textarea name="reply"></textarea></form>`, script: fill("textarea", 0, "for 12"),
			next: `<h2>Ticket 13: Login</h2><h3>Your reply</h3><form><textarea name="reply"></textarea></form>`, want: "reply=", reload: "reply" + newAbout},
		{name: "another number in the label", first: `<form><textarea name="reply" aria-label="Reply to 12"></textarea></form>`, script: fill("textarea", 0, "for 12"), next: `<form><textarea name="reply" aria-label="Reply to 13"></textarea></form>`,
			want: "reply=", reload: "reply" + newAbout},
		{name: "the open details of a record", first: rows(`<li>% <details><summary>More</summary>x</details></li>`, "ann", "bob", "cid"), script: `document.querySelectorAll('details')[1].open = true;`, next: rows(`<li class="r">% <details><summary>More</summary>x</details></li>`, "dee", "cid", "bob"),
			show: `[...document.querySelectorAll('#zone li')].filter((l) => l.querySelector('details').open).map((l) => l.firstChild.data.trim()).join()`, want: "bob"},
	})
}

// A field without a label is known by the text that stands for one.
func TestHotSwapKeepsTextUnderItsLabel(t *testing.T) {
	t.Parallel()
	const values = `[...document.querySelectorAll('#zone input')].map((x) => x.name + x.value).join()`
	columns := func(a, b string) string {
		return `<table><tr><th>` + a + `</th><th>` + b + `</th></tr><tr><td><input></td><td><input></td></tr></table>`
	}
	above := func(a, b string) string {
		return `<p>` + a + `</p><p><input></p><p>` + b + `</p><p><input></p>`
	}
	behind := func(a, b string) string {
		return `<p><input id="a"><label for="a">` + a + `</label></p><p><input id="b"><label for="b">` + b + `</label></p>`
	}
	beside := func(a, b string) string {
		return a + ` <span><input></span> ` + b + ` <span><input></span>`
	}
	reply := func(n string) string {
		return `<p>` + n + ` replies</p><form><textarea name="reply"></textarea></form>`
	}
	runTypedCases(t, []typedCase{
		{name: "column headings that changed places", first: columns("Price", "Count"), script: fill("#zone input", 0, "5"), next: columns("Count", "Price"), show: values, want: ",", reload: "input" + newField},
		{name: "texts above that changed places", first: above("Price", "Count"), script: fill("#zone input", 0, "5"), next: above("Count", "Price"), show: values, want: ",5"},
		{name: "labels behind that changed places", first: behind("Price", "Count"), script: fill("#zone input", 0, "5"), next: behind("Count", "Price"), show: values, want: ",", reload: "a" + newField},
		{name: "texts beside what the fields are in", first: beside("Price", "Count"), script: fill("#zone input", 0, "5"), next: beside("Count", "Price"), show: values, want: ",", reload: "input" + newField},
		{name: "new names for two fields that were drawn anew", first: `<div><input name="n" aria-label="Price"><input name="n" aria-label="Count"></div>`, script: fill("#zone input", 0, "5"),
			next: `<section><input name="n" aria-label="Weight"><input name="n" aria-label="Height"></section>`, show: values, want: "n,n", warned: saysDropped + "n"},
		{name: "a text above the form is no label", first: reply("3"), script: fill("textarea", 0, "hello"), next: reply("4"), want: "reply=hello"},
		{name: "a text stands for one field", first: `<p>Price <input name="from"><input name="to"></p>`, script: fill("#zone input", 0, "5"), next: `<p>Price <input name="to" size="4"><input name="from" size="4"></p>`, show: values, want: "to,from5"},
	})
}

// A field the edit turns into another field does not keep the text.
func TestHotSwapKeepsTextInItsField(t *testing.T) {
	t.Parallel()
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
		{name: "a ticked box that became another", first: `<input type="checkbox" name="perm" value="read">`, script: tick("[value=read]"), next: `<input type="checkbox" name="perm" value="delete">`, show: checked, want: "", warned: saysDropped + "perm"},
		{name: "ticked boxes in another order", first: form(`<input type="checkbox" name="p" value="read"><input type="checkbox" name="p" value="delete">`), script: tick("[value=read]"),
			next: `<div>` + form(`<input type="checkbox" name="p" value="delete"><input type="checkbox" name="p" value="read">`) + `</div>`, show: checked, want: "read"},
		{name: "another default choice", first: form(radio("a", " checked") + radio("b", "") + radio("c", "")), script: tick("[value=b]"), next: form(radio("a", "") + radio("b", "") + radio("c", " checked")), show: checked, want: "b"},
		{name: "a new default choice", first: form(radio("a", "") + radio("b", "")), script: tick("[value=b]"), next: form(radio("z", " checked") + radio("a", "") + radio("b", "")), show: checked, want: "b"},
		{name: "columns in another order", first: `<table>` + priceQty + `</table>`, script: fill("[aria-label=Price]", 0, "9"), next: `<table>` + qtyPrice + `</table>`, show: labels, want: "Qty=,Price=9"},
		{name: "fields wrapped in another order", first: `<div><input placeholder="First"><input placeholder="Last"></div>`, script: fill("[placeholder=First]", 0, "Ann"), next: `<section><input placeholder="Last"><input placeholder="First"></section>`, show: labels, want: "Last=,First=Ann"},
		{name: "fields in another order", first: `<input placeholder="First"><input placeholder="Last">`, script: fill("[placeholder=First]", 0, "Ann") + fill("[placeholder=Last]", 0, "Lee"), next: `<input class="w" placeholder="Last"><input class="w" placeholder="First">`, show: labels, want: "Last=Lee,First=Ann"},
		{name: "a label that another field had", first: `<div><input id="x" aria-label="Price"><input id="y" aria-label="Qty"></div>`, script: fill("#x", 0, "9"), next: `<div><input id="x" aria-label="Qty"><input id="y" aria-label="Price"></div>`, show: labels, want: "Qty=,Price=", reload: "x" + newField},
		{name: "a label that another field had, in a new box", first: `<div><input id="x" aria-label="Price"><input id="y" aria-label="Qty"></div>`, script: fill("#x", 0, "9"), next: `<section><input id="x" aria-label="Qty"><input id="y" aria-label="Price"></section>`, show: labels, want: "Qty=,Price=", warned: saysDropped + "x"},
		{name: "another placeholder", first: `<input name="q" placeholder="Find">`, script: fill("[name=q]", 0, "ann"), next: `<input name="q" placeholder="Search">`, show: labels, want: "Search=ann"},
		{name: "another label for a wrapped field", first: `<p><input name="n" aria-label="Name"></p>`, script: fill("[name=n]", 0, "Ann"), next: `<div><p><input name="n" aria-label="Full name"></p></div>`, show: labels, want: "Full name=Ann"},
		{name: "a password that became a name", first: form(`<input type="password" name="pw">`), script: fill("[name=pw]", 0, "hunter2"), next: form(`<input name="nick">`), want: "nick=", warned: saysDropped + "pw"},
		{name: "a password that everyone could read", first: form(`<input type="password" name="pw">`), script: fill("[name=pw]", 0, "hunter2"), next: form(`<input name="pw">`), want: "pw=", warned: saysDropped + "pw"},
		{name: "a text field that became a box", first: form(`<input name="q">`), script: fill("[name=q]", 0, "typed"), next: form(`<input type="checkbox" name="q">`), show: `document.querySelector('[name=q]').outerHTML`, want: `<input type="checkbox" name="q">`, warned: saysDropped + "q"},
		{name: "a text field that became an address", first: form(`<input name="q">`), script: fill("[name=q]", 0, "a@b.c"), next: form(`<input type="email" name="q">`), want: "q=a%40b.c"},
		{name: "another value from the server", first: form(`<input name="email" value="bob@x">`), script: fill("[name=email]", 0, "bobby@x"), next: form(`<input name="email" value="dee@x">`), want: "email=dee%40x", reload: "email" + newValue},
		{name: "the typed value from the server", first: form(`<input name="email" value="bob@x">`), script: fill("[name=email]", 0, "bobby@x"), next: form(`<input name="email" value="bobby@x">`), want: "email=bobby%40x"},
		{name: "another value from the server in a wrapped form", first: form(`<textarea name="bio">bob</textarea>`), script: fill("[name=bio]", 0, "bobby"), next: `<div>` + form(`<textarea name="bio">dee</textarea>`) + `</div>`, want: "bio=dee", reload: "bio" + newValue},
		{name: "a field typed in and put back", first: form(`<input name="email" value="bob@x">`), script: fill("[name=email]", 0, "bobby@x") + fill("[name=email]", 0, "bob@x"), next: form(`<input name="email" value="dee@x">`), want: "email=dee%40x"},
		{name: "a choice put back", first: form(pick("1", "2")), script: fill("select", 0, "2") + fill("select", 0, "1"), next: form(pick("4", "1", "2")), want: "who=4"},
		{name: "a choice whose first option is off", first: form(strings.Replace(pick("1", "2"), "<option", "<option disabled", 1)), next: form(`<b>x</b>` + strings.Replace(pick("1", "3", "2"), "<option", "<option disabled", 1)), want: "who=3"},
		{name: "a field that became another", first: form(`<input name="email" placeholder="Email">`), script: fill("[name=email]", 0, "a@b.c"), next: form(`<input name="phone" placeholder="Phone">`), want: "phone=", warned: saysDropped + "email"},
		{name: "a choice of several that was emptied", first: form(`<select name="who" multiple><option selected>ann</option><option>bob</option></select>`), script: `document.querySelector('option').selected = false;`,
			next: `<div>` + form(`<select name="who" multiple><option selected>ann</option><option>bob</option></select>`) + `</div>`, want: ""},
		{name: "a picked choice that went", first: form(radio("a", " checked") + radio("b", "") + radio("c", "")), script: tick("[value=b]"), next: form(radio("a", " checked") + radio("c", "")), show: checked, want: "a", warned: saysDropped + "plan"},
		{name: "a slider nobody moved", first: form(`<input type="range" name="vol">`), next: `<div>` + form(`<input type="range" name="vol" value="20">`) + `</div>`, want: "vol=20"},
		{name: "a slider nobody moved in a form with another address", first: `<form action="/a"><input type="range" name="vol"><input type="color" name="c"></form>`, next: `<form action="/b"><input type="range" name="vol"><input type="color" name="c"></form>`, want: "vol=50&c=%23000000"},
		{name: "a picked file", first: form(`<input type="file" name="cv">`), script: file, next: `<div>` + form(`<input type="file" name="cv">`) + `</div>`, show: chosen, want: "1"},
		{name: "a button's value", first: form(`<textarea name="body"></textarea><button name="to" value="7">Reply</button>`), script: fill("textarea", 0, "for 7"), next: form(`<textarea name="body"></textarea><button name="to" value="8">Reply</button>`), want: "body=", reload: "body" + newTarget},
		{name: "the name of a submit", first: form(`<textarea name="body"></textarea><input type="submit" name="to" value="7">`), script: fill("textarea", 0, "for 7"), next: form(`<textarea name="body"></textarea><input type="submit" name="cc" value="7">`), want: "body=", reload: "body" + newTarget},
		{name: "the name of a picture to press", first: form(`<textarea name="body"></textarea><input type="image" src="data:," alt="Go" name="to" value="7">`), script: fill("textarea", 0, "for 7"), next: form(`<textarea name="body"></textarea><input type="image" src="data:," alt="Go" name="cc" value="7">`), want: "body=", reload: "body" + newTarget},
		{name: "a hidden field that a script set and the edit took out", first: form(`<input type="hidden" name="tz"><input name="q">`), script: fill("[name=tz]", 0, "UTC"), next: form(`<input name="q">`), want: "q="},
		{name: "a list nobody chose from", first: `<form action="/a"><select name="who" size="3"><option>ann</option><option>bob</option></select></form>`, next: `<form action="/b"><select name="who" size="3"><option>ann</option><option>bob</option></select></form>`, want: ""},
		{name: "the first choice of a list", first: form(`<select name="who" size="3"><option>ann</option><option>bob</option></select>`), script: `document.querySelector('option').selected = true;`, next: `<div>` + form(`<select name="who" size="3"><option>ann</option><option>bob</option></select>`) + `</div>`, want: "who=ann"},
		{name: "a picked file and a button's value", first: form(`<input type="file" name="cv"><button name="to" value="7">Send</button>`), script: file, next: form(`<input type="file" name="cv"><button name="to" value="8">Send</button>`), show: chosen, want: "0", reload: "cv" + newTarget},
		{name: "a field nobody can type in", first: form(`<input name="id" value="7" readonly><textarea name="body"></textarea>`), script: fill("textarea", 0, "for 7"), next: form(`<input name="id" value="8" readonly><textarea name="body"></textarea>`), want: "id=8&body=", reload: "body" + newTarget},
		{name: "a hidden field outside the form", first: `<form id="f"><textarea name="body"></textarea></form><input type="hidden" form="f" name="id" value="7">`, script: fill("textarea", 0, "for 7"), next: `<form id="f"><textarea name="body"></textarea></form><input type="hidden" form="f" name="id" value="8">`, want: "body=&id=8", reload: "body" + newTarget},
		{name: "a field that moved to another form", first: `<form id="a" action="/a"></form><form id="b" action="/b"></form><input name="memo" form="a"><input name="other" form="b">`, script: fill("[name=memo]", 0, "m") + fill("[name=other]", 0, "o"),
			next: `<form id="a" action="/a"></form><form id="b" action="/b"></form><input name="memo" form="b"><input name="other" form="b">`, want: " memo=&other=", reload: "memo" + newTarget},
	})
	t.Run("half a number in a field that stays", func(t *testing.T) {
		b := firstBuild()
		b.raw = fixed(`<form><input type="number" id="n" name="n"></form>`)
		s := newSwapSite(t, b)
		s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings), chromedp.Focus(chromedp.CSS("#n")), chromedp.KeyEvent("1e"))
		b.raw = fixed(`<form><input type="number" id="n" name="n" class="w"></form>`)
		s.swapTo(b)
		s.want(`document.querySelector('#n').validity.badInput + (window.__warned || '')`, "true")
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
				return fmt.Sprintf(`<form id="zone"%s><input name="at" value="time %d" readonly><input name="ref" value="ref %d"><textarea name="log">log %d</textarea><textarea name="body"></textarea></form>`, class, n, n, n)
			}
		}
		b := firstBuild()
		b.raw = form("")
		s := newSwapSite(t, b)
		s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings+fill("[name=ref]", 0, "mine")+fill("[name=body]", 0, "hello")))
		b.raw = form(` class="wide"`)
		s.swapTo(b)
		s.want(`['ref', 'body'].map((n) => document.querySelector('#zone').elements[n].value).join()`, "mine,hello")
		s.want(`window.__warned || ''`, "")
	})
	t.Run("a number in a heading that every render draws anew", func(t *testing.T) {
		var renders atomic.Int64
		page := func(more string) func() string {
			return func() string {
				return fmt.Sprintf(`<div id="zone"><h2 title="at %[1]d">Visit %[1]d</h2>%[2]s<textarea></textarea></div>`, renders.Add(1), more)
			}
		}
		b := firstBuild()
		b.raw = page("")
		s := newSwapSite(t, b)
		s.do("type", chromedp.Evaluate[chromedp.Void](hearWarnings+fill("#zone textarea", 0, "hello")))
		b.raw = page("<b>new</b>")
		s.swapTo(b)
		s.want(`document.querySelector('#zone textarea').value + (window.__warned || '')`, "hello")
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
		s.want(`window.__warned || ''`, saysDropped+"body")
	})
}

// A script of the page may have tied a row to its record when it loaded.
func TestHotSwapDrawsAnotherRecordAnew(t *testing.T) {
	t.Parallel()
	const js = `window.__extra = 1; window.__log = []; for (const b of document.querySelectorAll('.del')) { const id = b.closest('li').dataset.id; b.addEventListener('click', () => window.__log.push(id)); }`
	const clicks = `(() => { window.__log = []; return [...document.querySelectorAll('#zone li')].map((l) => { const n = window.__log.length; l.querySelector('.del').click(); return l.querySelector('span').textContent + ':' + (window.__log[n] || ''); }).join(); })()`
	list := func(more string, names ...string) func() string {
		return fixed(`<ul id="zone">` + repeated(replacer(`<li data-id="%"><span>%</span><button type="button" class="del">Delete</button>`+more+`</li>`), names...) + `</ul>`)
	}
	colorSize := func(ids ...string) func() string {
		return fixed(strings.NewReplacer("ID0", ids[0], "ID1", ids[1]).Replace(`<div id="zone"><ul><li data-id="ID0"><span>x</span><button type="button" class="del">Delete</button><input name="color"></li><li data-id="ID1"><span>y</span><button type="button" class="del">Delete</button><input name="size"></li></ul></div>`))
	}
	t.Run("another record with the same fields", func(t *testing.T) {
		b := firstBuild()
		b.js, b.raw = js, colorSize("ann", "bob")
		s := newSwapSite(t, b)
		b.raw = colorSize("dee", "bob")
		s.swapTo(b)
		s.want(clicks, "x:,y:bob")
	})
	for name, tc := range map[string]struct {
		next func() string
		want string
	}{
		"other rows":                {list("<i>new</i>", "bob", "cid"), "bob:bob,cid:"},
		"one other record":          {list("", "ann", "dee"), "ann:ann,dee:"},
		"an edit to each":           {list("<i>new</i>", "ann", "bob"), "ann:ann,bob:bob"},
		"one more of the same name": {list("<i>new</i>", "ann", "bob ray", "bob"), "ann:ann,bob ray:,bob:bob"},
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
		{name: "a row the page hid, wired differently", first: zone(`<ul><li data-cui-rpc="/a/1">ann</li><li data-cui-rpc="/a/2">bob</li></ul>`), script: `document.querySelector('#zone li').hidden = true;`, next: zone(`<ul><li data-cui-rpc="/b/1">ann</li><li data-cui-rpc="/b/2">bob</li></ul>`), want: map[string]string{`document.querySelector('#zone li').hidden + document.querySelector('#zone li').getAttribute('data-cui-rpc')`: "true/b/1"}},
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
	t.Parallel()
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
		{name: "the strip is wrapped", first: tabs("A", "B"), script: openB, next: func(b *swapBuild) {
			tabs("X", "A", "B")(b)
			b.raw = fixed("<section>" + b.raw() + "</section>")
		}, want: map[string]string{shown: "pane B"}},
		{name: "it gets another label", first: tabs("A", "B"), script: openB, next: tabs("A", "Bee"), want: map[string]string{shown: "pane Bee"}},
	})
}

// What a component shows of the user's own input is no reason to reload.
func TestHotSwapBesideAComponentInUse(t *testing.T) {
	t.Parallel()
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
