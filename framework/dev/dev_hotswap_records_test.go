package dev_test

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/router"
	"github.com/DonaldMurillo/gofastr/framework/dev"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/DonaldMurillo/gofastr/internal/devmode"
)

const (
	saysDropped = "[gofastr] the edit replaced a field you had typed in: "
	newTarget   = ", and the edit changes what its form sends, or where"
	newValue    = ", and the server now puts another value there"
	newAbout    = ", and the page around it is about something else now"
	newField    = ", and it is another field now"
	deleteAnn   = `<a href="/delete/ann">Delete</a>`
	sent        = `[...document.querySelectorAll('#zone form')].map((f) => new URLSearchParams(new FormData(f)).toString()).join(' ')`
)

type typedCase struct {
	name, first, script, next string
	show, want, warned        string
	reload                    string
}

func runTypedCases(t *testing.T, cases []typedCase) {
	t.Helper()
	devEnv(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := firstBuild()
			b.raw = fixed(`<div id="zone">` + tc.first + `</div>`)
			s := newSwapSite(t, b)
			s.js(`(() => { ` + hearWarnings + tc.script + ` })()`)
			b.raw = fixed(`<div id="zone">` + tc.next + `</div>`)
			if tc.reload == "" {
				s.swapTo(b)
			} else {
				s.reloadTo(b, "you had typed in "+tc.reload)
			}
			s.want(cmp.Or(tc.show, sent), tc.want)
			s.want(`window.__warned || ''`, tc.warned)
		})
	}
}

func zoned(v string) func(*swapBuild) { return markup(`<div id="zone">` + v + `</div>`) }
func fill(sel string, i int, v string) string {
	return fmt.Sprintf(`document.querySelectorAll(%q)[%d].value = %q;`, sel, i, v)
}
func tick(sel string) string { return fmt.Sprintf(`document.querySelector(%q).click();`, sel) }
func repeated(row func(string) string, names ...string) string {
	var b strings.Builder
	for _, n := range names {
		b.WriteString(row(n))
	}
	return b.String()
}
func replacer(tpl string) func(string) string {
	return func(n string) string { return strings.ReplaceAll(tpl, "%", n) }
}

func TestHotSwapKeepsTextWithItsRecord(t *testing.T) {
	t.Parallel()
	ppl := map[string]string{"1": "ann", "2": "bob", "3": "cid", "4": "dee"}
	grid := func(attrs string, ids ...string) string {
		return `<form><table>` + repeated(func(id string) string {
			return `<tr` + attrs + `><td><input type="hidden" name="id" value="` + id + `"><input name="name" value="` + ppl[id] + `"></td><td><input name="qty"></td></tr>`
		}, ids...) + `</table></form>`
	}
	lines := func(items ...string) string {
		var rows [][]render.HTML
		for i, v := range items {
			rows = append(rows, []render.HTML{html.Input(html.InputConfig{Type: "text", Name: fmt.Sprintf("lines[%d].item", i), Value: v}), html.Input(html.InputConfig{Type: "text", Name: fmt.Sprintf("lines[%d].qty", i)})})
		}
		return `<form>` + string(ui.FormRepeater(ui.FormRepeaterConfig{Name: "lines", ID: "lines", Items: rows})) + `</form>`
	}
	rows := func(tpl string, names ...string) string { return repeated(replacer(tpl), names...) }
	at := func(tpl string, vals ...string) string {
		for _, v := range vals {
			tpl = strings.Replace(tpl, "@", v, 1)
		}
		return tpl
	}
	const values = `[...document.querySelectorAll('#zone input, #zone textarea')].map((x) => x.value).join()`
	const repShow = `[...document.querySelectorAll('#zone [name$=item], #zone [name$=qty]')].map((x) => x.value).join()`
	const pic, said, ago, indexed = `<li><img alt="%" src="data:,"><input></li>`, `<div class="r"><input aria-label="Quantity for %" name="qty"></div>`, `<li>% <time>@</time><textarea name="reply"></textarea></li>`, `<li>% <input name="q[@]"></li>`
	bobs := fill("[name=qty]", 1, "bobs")
	runTypedCases(t, []typedCase{
		{"a grid in another order", grid("", "1", "2", "3", "4"), bobs, grid("", "4", "3", "2", "1"), "", "id=4&name=dee&qty=&id=3&name=cid&qty=&id=2&name=bob&qty=bobs&id=1&name=ann&qty=", "", ""},
		{"a grid with another class and one row more", grid("", "1", "2"), bobs, grid(` class="r"`, "4", "1", "2"), "", "id=4&name=dee&qty=&id=1&name=ann&qty=&id=2&name=bob&qty=bobs", "", ""},
		{"another record in a grid", grid("", "1", "2"), bobs, grid("", "1", "4"), "", "id=1&name=ann&qty=&id=4&name=dee&qty=", saysDropped + "qty", ""},
		{"a line inserted in a repeater", lines("bolts", "nuts"), fill(`[name="lines[1].qty"]`, 0, "12"), lines("anvils", "bolts", "nuts"), repShow, "anvils,,bolts,,nuts,", saysDropped + "lines[1].qty", ""},
		{"another line in a repeater", lines("bolts", "nuts"), fill(`[name="lines[1].qty"]`, 0, "12"), lines("bolts", "paint"), repShow, "bolts,,paint,", saysDropped + "lines[1].qty", ""},
		{"names that are positions", at(rows(indexed, "ann", "bob"), "0", "1"), fill("#zone input", 1, "bobs"), at(rows(indexed, "ann", "dee"), "0", "1"), values, ",", saysDropped + "q[1]", ""},
		{"rows told apart by a picture", rows(pic, "ann", "bob"), fill("#zone input", 1, "bobs"), rows(pic, "ann", "dee"), values, ",", saysDropped + "input", ""},
		{"rows told apart by an id", rows(`<li id="%"><input name="q"></li>`, "ann", "bob"), fill("#zone input", 1, "bobs"), rows(`<li id="%"><input name="q"></li>`, "ann", "dee"), values, ",", saysDropped + "q", ""},
		{"fields told apart by their label", rows(said, "ann", "bob"), fill("#zone input", 1, "bobs"), rows(said, "ann", "dee"), values, ",", saysDropped + "qty", ""},
		{"cards of another class each", `<div class="card new">ann <input name="q"></div><div class="card">bob <input name="q"></div>`, fill("#zone input", 0, "anns"), `<div class="card new">dee <input name="q"></div><div class="card">bob <input name="q"></div>`, values, ",", saysDropped + "q", ""},
		{"a card built unlike the others", `<div class="card"><p>ann</p><i></i><input name="q"></div><div class="card"><p>bob</p><input name="q"></div>`, fill("#zone input", 0, "anns"), `<div class="card"><p>dee</p><i></i><input name="q"></div><div class="card"><p>bob</p><input name="q"></div>`, values, ",", saysDropped + "q", ""},
		{"rows told apart by the text of a label", rows(`<div class="r"><label>% <input name="q"></label></div>`, "ann", "bob"), fill("#zone input", 1, "bobs"), rows(`<div class="r"><label>% <input name="q"></label></div>`, "ann", "dee"), values, ",", saysDropped + "q", ""},
		{"a card built unlike the others, and a new one like it", `<div class="card"><p>ann</p><i></i><input name="q"></div><div class="card"><p>bob</p><input name="q"></div>`, fill("#zone input", 0, "anns"), `<div class="card"><p>dee</p><i></i><input name="q"></div><div class="card"><p>ann</p><i></i><input name="q"><b>new</b></div><div class="card"><p>bob</p><input name="q"></div>`, values, ",anns,", "", ""},
		{"a time that went on", at(rows(ago, "ann", "bob"), "2 min ago", "5 min ago"), fill("textarea", 1, "hi bob"), at(rows(ago, "ann", "bob"), "3 min ago", "6 min ago"), values, ",hi bob", "", ""},
		{"a time that went on, before the name", at(rows(`<li>@<b>%</b><input name="q"></li>`, "ann", "bob"), "2 min ago", "5 min ago"), fill("#zone input", 1, "bobs"), at(rows(`<li>@<b>%</b><input name="q"></li>`, "ann", "bob"), "3 min ago", "6 min ago"), values, ",bobs", "", ""},
		{"another word for a button that not every row has", `<li>you <input name="q"></li>` + rows(`<li>% <button type="button">Delete</button><input name="q"></li>`, "bob", "cid"), fill("#zone input", 1, "bobs"), `<li>you <input name="q"></li>` + rows(`<li>% <button type="button">Remove</button><input name="q"></li>`, "bob", "cid"), values, ",bobs,", "", ""},
		{"another heading for an article alone", `<article><h2>Contact us</h2><input name="nm"></article>`, fill("#zone input", 0, "Ann"), `<article><h2>Get in touch</h2><input name="nm"></article>`, values, "Ann", "", ""},
		{"another heading for a box beside a part of another kind", `<div class="intro">Hi <a href="/">Home</a></div><div class="box"><p>Contact us</p><input></div>`, fill("#zone input", 0, "Ann"), `<div class="intro">Hi <a href="/">Home</a></div><div class="box"><p>Get in touch</p><input></div>`, values, "Ann", "", ""},
		{"another name for a record with the same hidden id", `<ul><li>Ann <input type="hidden" name="id" value="ann"><input name="q"></li><li>Bob <input type="hidden" name="id" value="bob"><input name="q"></li></ul>`, fill("[name=q]", 1, "bobs"), `<ul><li>Ann <input type="hidden" name="id" value="ann"><input name="q"></li><li>Robert <input type="hidden" name="id" value="bob"><input name="q"></li></ul>`, values, "ann,,bob,", saysDropped + "q", ""},
		{"a field that moved to another record", `<ul><li>ann <a href="/a">Open</a><input name="q"></li><li>bob <a href="/b">Open</a></li></ul>`, fill("#zone input", 0, "anns"), `<ul><li>ann <a href="/a">Open</a></li><li>bob <a href="/b">Open</a><input name="q"></li></ul>`, values, "", saysDropped + "q", ""},
		{"another number in the heading", `<h2>Ticket 12</h2><p>x</p><form><textarea name="reply"></textarea></form>`, fill("textarea", 0, "for 12"), `<h2>Ticket 13</h2><p>x</p><form><textarea name="reply"></textarea></form>`, "", "reply=", "", "reply" + newAbout},
		{"another number in another section", `<h2>Step 1</h2><p>x</p><h2>Contact</h2><form><textarea name="reply"></textarea></form><h2>Step 2</h2>`, fill("textarea", 0, "hello"), `<h2>Step 2</h2><p>x</p><h2>Contact</h2><form><textarea name="reply"></textarea></form><h2>Step 3</h2>`, "", "reply=hello", "", ""},
		{"another label for a field with only an id", `<p><label for="a">Note</label><input id="a"></p><p><label for="b">More</label><input id="b"></p>`, fill("#zone input", 0, "Ann"), `<p><label for="a">Notes</label><input id="a"></p><p><label for="b">More</label><input id="b"></p>`, values, "Ann,", "", ""},
		{"a new address of the same record", rows(`<li>% <a href="/edit/%">Edit</a><input name="q"></li>`, "ann", "bob"), fill("#zone input", 1, "bobs"), rows(`<li>% <a href="/people/%">Edit</a><input name="q"></li>`, "ann", "bob"), values, ",bobs", "", ""},
		{"another record with the same state", `<ul><li>due <a href="/edit/ann">ann</a><input name="q"></li><li>paid <a href="/edit/bob">bob</a><input name="q"></li></ul>`, fill("#zone input", 1, "bobs"), `<ul><li>due <a href="/edit/ann">ann</a><input name="q"></li><li>paid <a href="/edit/dee">dee</a><input name="q"></li></ul>`, values, ",", saysDropped + "q", ""},
		{"a name that is part of another", rows(`<li>% <input name="q"></li>`, "Lamp", "Lamp XL"), fill("#zone input", 0, "for the lamp"), rows(`<li>% <b>new</b><input name="q"></li>`, "Lamp XL", "Lamp"), values, ",for the lamp", "", ""},
		{"names that begin alike", rows(`<li>Ann % <input name="q"></li>`, "Lee", "Ray"), fill("#zone input", 1, "for ray"), rows(`<li>Ann % <input name="q"></li>`, "Lee", "Dee"), values, ",", saysDropped + "q", ""},
		{"names that differ in a number", rows(`<li>Room % <input name="q"></li>`, "12", "13"), fill("#zone input", 1, "for 13"), rows(`<li>Room % <input name="q"></li>`, "12", "14"), values, ",", saysDropped + "q", ""},
		{"a newer order of the same customer", rows(`<li>% <input name="q"></li>`, "#12 ann", "#11 bob"), fill("#zone input", 0, "for 12"), rows(`<li>% <b>x</b><input name="q"></li>`, "#13 ann", "#12 ann", "#11 bob"), values, ",for 12,", "", ""},
		{"a new record in the state of another", rows(`<li>% <input name="q"></li>`, "paid ann", "due bob"), fill("#zone input", 0, "for ann"), rows(`<li>% <b>x</b><input name="q"></li>`, "paid dee", "paid ann", "due bob"), values, ",for ann,", "", ""},
		{"fields that stand after their terms", `<dl>` + rows(`<dt>%</dt><dd><input name="q"></dd>`, "ann", "bob") + `</dl>`, fill("#zone input", 0, "anns"), `<dl>` + rows(`<dt>%</dt><dd><input name="q"></dd>`, "dee", "bob") + `</dl>`, values, ",", saysDropped + "q", ""},
		{"two rows for each record", `<table>` + rows(`<tr><td>%</td></tr><tr><td><input name="q"></td></tr>`, "ann", "bob") + `</table>`, fill("#zone input", 0, "anns"), `<table>` + rows(`<tr><td>%</td></tr><tr><td><input name="q"></td></tr>`, "dee", "bob") + `</table>`, values, ",", saysDropped + "q", ""},
		{"a term with two answers", `<dl><dt>ann</dt><dd>red</dd><dd>tall <input name="q"></dd><dt>bob</dt><dd>blue</dd><dd>short <input name="q"></dd></dl>`, fill("#zone input", 0, "anns"), `<dl><dt>dee</dt><dd>red</dd><dd>tall <input name="q"></dd><dt>bob</dt><dd>blue</dd><dd>short <input name="q"></dd></dl>`, values, ",", saysDropped + "q", ""},
		{"a row that repeats a word of the one it belongs to", `<table>` + rows(`<tr><td>%</td><td>open</td></tr><tr><td>open <input name="q"></td></tr>`, "ann", "bob") + `</table>`, fill("#zone input", 0, "anns"), `<table>` + rows(`<tr><td>%</td><td>open</td></tr><tr><td>open <input name="q"></td></tr>`, "dee", "bob") + `</table>`, values, ",", saysDropped + "q", ""},
		{"a time of day that went on", at(rows(ago, "ann", "bob"), "12:01", "12:02"), fill("textarea", 1, "hi bob"), at(rows(ago, "ann", "bob"), "12:05", "12:06"), values, ",hi bob", "", ""},
		{"another word in a bar beside cards", `<div class="bar">Find <input name="find"></div>` + rows(`<div class="card">% <input name="q"></div>`, "ann", "bob"), fill("#zone input", 0, "cid"), `<div class="bar">Search <input name="find"></div>` + rows(`<div class="card">% <input name="q"></div>`, "ann", "bob"), values, "cid,,", "", ""},
		{"a list that became a table", rows(`<li>% <input name="q"></li>`, "ann", "bob"), fill("#zone input", 1, "bobs"), `<table>` + rows(`<tr><td>%</td><td><input name="q"></td></tr>`, "bob", "ann") + `</table>`, values, "bobs,", "", ""},
		{"a field that went into a card", `<p>Note <input name="note"></p>`, fill("#zone input", 0, "hello"), `<div class="card">Note <input name="note"></div><div class="card">Mail <input name="mail"></div>`, values, "hello,", "", ""},
		{"a field that went into the card of a record", `<p>Note <input name="note"></p>`, fill("#zone input", 0, "hello"), `<div class="card">Note <b>dee</b><input name="note"></div><div class="card">Mail <input name="mail"></div>`, values, ",", saysDropped + "note", ""},
		{"one more row with a number above a field", `<section><ul><li><h3>Order 12</h3></li><li><h3>Order 13</h3></li></ul></section><section><p>Reply <textarea name="reply"></textarea></p></section>`, fill("textarea", 0, "hello"), `<section><ul><li><h3>Order 12</h3></li><li><h3>Order 13</h3></li><li><h3>Order 14</h3></li></ul></section><section><p>Reply <textarea name="reply" class="wide"></textarea></p></section>`, values, "hello", "", ""},
		{"an attribute that went", `<div data-testid="reply"><textarea name="reply"></textarea></div>`, fill("textarea", 0, "hello"), `<div><textarea name="reply"></textarea></div>`, values, "hello", "", ""},
		{"a card with one more class", `<div class="top card">ann <input name="q"></div><div class="card">bob <input name="q"></div>`, fill("#zone input", 0, "anns"), `<div class="top card">dee <input name="q"></div><div class="card">bob <input name="q"></div>`, values, ",", saysDropped + "q", ""},
		{"labels that changed places", `<form><label for="a">ann</label><input id="a" name="q"><label for="b">bob</label><input id="b" name="q"></form>`, fill("#zone input", 1, "bobs"), `<form><label for="a">bob</label><input id="a" name="q"><label for="b">ann</label><input id="b" name="q"></form>`, values, ",", "", "q" + newField},
		{"another record in a card alone", `<div class="card" data-id="2"><h3>bob</h3><input name="q"></div>`, fill("#zone input", 0, "bobs"), `<div class="card" data-id="4"><h3>dee</h3><input name="q"></div>`, values, "", "", "q" + newAbout},
		{"another number in a heading above the last one", `<h2>Ticket 12: Printer</h2><h3>Your reply</h3><form><textarea name="reply"></textarea></form>`, fill("textarea", 0, "for 12"), `<h2>Ticket 13: Login</h2><h3>Your reply</h3><form><textarea name="reply"></textarea></form>`, "", "reply=", "", "reply" + newAbout},
		{"another number in the label", `<form><textarea name="reply" aria-label="Reply to 12"></textarea></form>`, fill("textarea", 0, "for 12"), `<form><textarea name="reply" aria-label="Reply to 13"></textarea></form>`, "", "reply=", "", "reply" + newAbout},
		{"the open details of a record", rows(`<li>% <details><summary>More</summary>x</details></li>`, "ann", "bob", "cid"), `document.querySelectorAll('details')[1].open = true;`, rows(`<li class="r">% <details><summary>More</summary>x</details></li>`, "dee", "cid", "bob"), `[...document.querySelectorAll('#zone li')].filter((l) => l.querySelector('details').open).map((l) => l.firstChild.data.trim()).join()`, "bob", "", ""},
	})
}

func TestHotSwapKeepsTextUnderItsLabel(t *testing.T) {
	t.Parallel()
	const values = `[...document.querySelectorAll('#zone input')].map((x) => x.name + x.value).join()`
	columns := func(a, b string) string {
		return `<table><tr><th>` + a + `</th><th>` + b + `</th></tr><tr><td><input></td><td><input></td></tr></table>`
	}
	above := func(a, b string) string { return `<p>` + a + `</p><p><input></p><p>` + b + `</p><p><input></p>` }
	behind := func(a, b string) string {
		return `<p><input id="a"><label for="a">` + a + `</label></p><p><input id="b"><label for="b">` + b + `</label></p>`
	}
	beside := func(a, b string) string { return a + ` <span><input></span> ` + b + ` <span><input></span>` }
	reply := func(n string) string {
		return `<p>` + n + ` replies</p><form><textarea name="reply"></textarea></form>`
	}
	runTypedCases(t, []typedCase{
		{"column headings that changed places", columns("Price", "Count"), fill("#zone input", 0, "5"), columns("Count", "Price"), values, ",", "", "input" + newField},
		{"texts above that changed places", above("Price", "Count"), fill("#zone input", 0, "5"), above("Count", "Price"), values, ",5", "", ""},
		{"labels behind that changed places", behind("Price", "Count"), fill("#zone input", 0, "5"), behind("Count", "Price"), values, ",", "", "a" + newField},
		{"texts beside what the fields are in", beside("Price", "Count"), fill("#zone input", 0, "5"), beside("Count", "Price"), values, ",", "", "input" + newField},
		{"new names for two fields that were drawn anew", `<div><input name="n" aria-label="Price"><input name="n" aria-label="Count"></div>`, fill("#zone input", 0, "5"), `<section><input name="n" aria-label="Weight"><input name="n" aria-label="Height"></section>`, values, "n,n", saysDropped + "n", ""},
		{"a text above the form is no label", reply("3"), fill("textarea", 0, "hello"), reply("4"), "", "reply=hello", "", ""},
		{"a text stands for one field", `<p>Price <input name="from"><input name="to"></p>`, fill("#zone input", 0, "5"), `<p>Price <input name="to" size="4"><input name="from" size="4"></p>`, values, "to,from5", "", ""},
	})
}

func TestHotSwapKeepsTextInItsField(t *testing.T) {
	t.Parallel()
	const checked = `[...document.querySelectorAll('#zone :checked')].map((x) => x.value).join()`
	const labels = `[...document.querySelectorAll('#zone input')].map((x) => (x.getAttribute('aria-label') || x.placeholder) + '=' + x.value).join()`
	const file = `const d = new DataTransfer(); d.items.add(new File(['x'], 'cv.txt')); document.querySelector('[type=file]').files = d.files;`
	const chosen = `document.querySelector('[type=file]').files.length`
	radio := func(v, more string) string {
		return `<label><input type="radio" name="plan" value="` + v + `"` + more + `></label>`
	}
	pick := func(opts ...string) string {
		m := map[string]string{"1": "ann", "2": "bob", "3": "cid", "4": "dee"}
		return `<select name="who">` + repeated(func(o string) string { return `<option value="` + o + `">` + m[o] + `</option>` }, opts...) + `</select>`
	}
	form := replacer(`<form>%</form>`)
	runTypedCases(t, []typedCase{
		{"a chosen option that became another", form(pick("1", "2")), fill("select", 0, "2"), form(pick("1", "4")), "", "who=1", saysDropped + "who", ""},
		{"a chosen option with another label", form(pick("1", "2")), fill("select", 0, "2"), strings.Replace(form(pick("1", "2")), "bob", "Bob", 1), "", "who=2", "", ""},
		{"one of two chosen options that went", form(strings.Replace(pick("1", "2", "3"), "<select", "<select multiple", 1)), `for (const i of [0, 1]) document.querySelector('select').options[i].selected = true;`, form(strings.Replace(pick("1", "3"), "<select", "<select multiple", 1)), "", "who=1", saysDropped + "who", ""},
		{"a ticked box that became another", `<input type="checkbox" name="perm" value="read">`, tick("[value=read]"), `<input type="checkbox" name="perm" value="delete">`, checked, "", saysDropped + "perm", ""},
		{"ticked boxes in another order", form(`<input type="checkbox" name="p" value="read"><input type="checkbox" name="p" value="delete">`), tick("[value=read]"), `<div>` + form(`<input type="checkbox" name="p" value="delete"><input type="checkbox" name="p" value="read">`) + `</div>`, checked, "read", "", ""},
		{"another default choice", form(radio("a", " checked") + radio("b", "") + radio("c", "")), tick("[value=b]"), form(radio("a", "") + radio("b", "") + radio("c", " checked")), checked, "b", "", ""},
		{"a new default choice", form(radio("a", "") + radio("b", "")), tick("[value=b]"), form(radio("z", " checked") + radio("a", "") + radio("b", "")), checked, "b", "", ""},
		{"columns in another order", `<table><tr><td>ann</td><td><input aria-label="Price"></td><td><input aria-label="Qty"></td></tr></table>`, fill("[aria-label=Price]", 0, "9"), `<table><tr><td>ann</td><td class="n"><input aria-label="Qty"></td><td class="n"><input aria-label="Price"></td></tr></table>`, labels, "Qty=,Price=9", "", ""},
		{"fields wrapped in another order", `<div><input placeholder="First"><input placeholder="Last"></div>`, fill("[placeholder=First]", 0, "Ann"), `<section><input placeholder="Last"><input placeholder="First"></section>`, labels, "Last=,First=Ann", "", ""},
		{"fields in another order", `<input placeholder="First"><input placeholder="Last">`, fill("[placeholder=First]", 0, "Ann") + fill("[placeholder=Last]", 0, "Lee"), `<input class="w" placeholder="Last"><input class="w" placeholder="First">`, labels, "Last=Lee,First=Ann", "", ""},
		{"a label that another field had", `<div><input id="x" aria-label="Price"><input id="y" aria-label="Qty"></div>`, fill("#x", 0, "9"), `<div><input id="x" aria-label="Qty"><input id="y" aria-label="Price"></div>`, labels, "Qty=,Price=", "", "x" + newField},
		{"a label that another field had, in a new box", `<div><input id="x" aria-label="Price"><input id="y" aria-label="Qty"></div>`, fill("#x", 0, "9"), `<section><input id="x" aria-label="Qty"><input id="y" aria-label="Price"></section>`, labels, "Qty=,Price=", saysDropped + "x", ""},
		{"another placeholder", `<input name="q" placeholder="Find">`, fill("[name=q]", 0, "ann"), `<input name="q" placeholder="Search">`, labels, "Search=ann", "", ""},
		{"another label for a wrapped field", `<p><input name="n" aria-label="Name"></p>`, fill("[name=n]", 0, "Ann"), `<div><p><input name="n" aria-label="Full name"></p></div>`, labels, "Full name=Ann", "", ""},
		{"a password that became a name", form(`<input type="password" name="pw">`), fill("[name=pw]", 0, "hunter2"), form(`<input name="nick">`), "", "nick=", saysDropped + "pw", ""},
		{"a password that everyone could read", form(`<input type="password" name="pw">`), fill("[name=pw]", 0, "hunter2"), form(`<input name="pw">`), "", "pw=", saysDropped + "pw", ""},
		{"a text field that became a box", form(`<input name="q">`), fill("[name=q]", 0, "typed"), form(`<input type="checkbox" name="q">`), `document.querySelector('[name=q]').outerHTML`, `<input type="checkbox" name="q">`, saysDropped + "q", ""},
		{"a text field that became an address", form(`<input name="q">`), fill("[name=q]", 0, "a@b.c"), form(`<input type="email" name="q">`), "", "q=a%40b.c", "", ""},
		{"another value from the server", form(`<input name="email" value="bob@x">`), fill("[name=email]", 0, "bobby@x"), form(`<input name="email" value="dee@x">`), "", "email=dee%40x", "", "email" + newValue},
		{"the typed value from the server", form(`<input name="email" value="bob@x">`), fill("[name=email]", 0, "bobby@x"), form(`<input name="email" value="bobby@x">`), "", "email=bobby%40x", "", ""},
		{"another value from the server in a wrapped form", form(`<textarea name="bio">bob</textarea>`), fill("[name=bio]", 0, "bobby"), `<div>` + form(`<textarea name="bio">dee</textarea>`) + `</div>`, "", "bio=dee", "", "bio" + newValue},
		{"a field typed in and put back", form(`<input name="email" value="bob@x">`), fill("[name=email]", 0, "bobby@x") + fill("[name=email]", 0, "bob@x"), form(`<input name="email" value="dee@x">`), "", "email=dee%40x", "", ""},
		{"a choice put back", form(pick("1", "2")), fill("select", 0, "2") + fill("select", 0, "1"), form(pick("4", "1", "2")), "", "who=4", "", ""},
		{"a choice whose first option is off", form(strings.Replace(pick("1", "2"), "<option", "<option disabled", 1)), "", form(`<b>x</b>` + strings.Replace(pick("1", "3", "2"), "<option", "<option disabled", 1)), "", "who=3", "", ""},
		{"a field that became another", form(`<input name="email" placeholder="Email">`), fill("[name=email]", 0, "a@b.c"), form(`<input name="phone" placeholder="Phone">`), "", "phone=", saysDropped + "email", ""},
		{"a choice of several that was emptied", form(`<select name="who" multiple><option selected>ann</option><option>bob</option></select>`), `document.querySelector('option').selected = false;`, `<div>` + form(`<select name="who" multiple><option selected>ann</option><option>bob</option></select>`) + `</div>`, "", "", "", ""},
		{"a picked choice that went", form(radio("a", " checked") + radio("b", "") + radio("c", "")), tick("[value=b]"), form(radio("a", " checked") + radio("c", "")), checked, "a", saysDropped + "plan", ""},
		{"a slider nobody moved", form(`<input type="range" name="vol">`), "", `<div>` + form(`<input type="range" name="vol" value="20">`) + `</div>`, "", "vol=20", "", ""},
		{"a slider nobody moved in a form with another address", `<form action="/a"><input type="range" name="vol"><input type="color" name="c"></form>`, "", `<form action="/b"><input type="range" name="vol"><input type="color" name="c"></form>`, "", "vol=50&c=%23000000", "", ""},
		{"a picked file", form(`<input type="file" name="cv">`), file, `<div>` + form(`<input type="file" name="cv">`) + `</div>`, chosen, "1", "", ""},
		{"a button's value", form(`<textarea name="body"></textarea><button name="to" value="7">Reply</button>`), fill("textarea", 0, "for 7"), form(`<textarea name="body"></textarea><button name="to" value="8">Reply</button>`), "", "body=", "", "body" + newTarget},
		{"the name of a submit", form(`<textarea name="body"></textarea><input type="submit" name="to" value="7">`), fill("textarea", 0, "for 7"), form(`<textarea name="body"></textarea><input type="submit" name="cc" value="7">`), "", "body=", "", "body" + newTarget},
		{"the name of a picture to press", form(`<textarea name="body"></textarea><input type="image" src="data:," alt="Go" name="to" value="7">`), fill("textarea", 0, "for 7"), form(`<textarea name="body"></textarea><input type="image" src="data:," alt="Go" name="cc" value="7">`), "", "body=", "", "body" + newTarget},
		{"a hidden field that a script set and the edit took out", form(`<input type="hidden" name="tz"><input name="q">`), fill("[name=tz]", 0, "UTC"), form(`<input name="q">`), "", "q=", "", ""},
		{"a list nobody chose from", `<form action="/a"><select name="who" size="3"><option>ann</option><option>bob</option></select></form>`, "", `<form action="/b"><select name="who" size="3"><option>ann</option><option>bob</option></select></form>`, "", "", "", ""},
		{"the first choice of a list", form(`<select name="who" size="3"><option>ann</option><option>bob</option></select>`), `document.querySelector('option').selected = true;`, `<div>` + form(`<select name="who" size="3"><option>ann</option><option>bob</option></select>`) + `</div>`, "", "who=ann", "", ""},
		{"a picked file and a button's value", form(`<input type="file" name="cv"><button name="to" value="7">Send</button>`), file, form(`<input type="file" name="cv"><button name="to" value="8">Send</button>`), chosen, "0", "", "cv" + newTarget},
		{"a field nobody can type in", form(`<input name="id" value="7" readonly><textarea name="body"></textarea>`), fill("textarea", 0, "for 7"), form(`<input name="id" value="8" readonly><textarea name="body"></textarea>`), "", "id=8&body=", "", "body" + newTarget},
		{"a hidden field outside the form", `<form id="f"><textarea name="body"></textarea></form><input type="hidden" form="f" name="id" value="7">`, fill("textarea", 0, "for 7"), `<form id="f"><textarea name="body"></textarea></form><input type="hidden" form="f" name="id" value="8">`, "", "body=&id=8", "", "body" + newTarget},
		{"a field that moved to another form", `<form id="a" action="/a"></form><form id="b" action="/b"></form><input name="memo" form="a"><input name="other" form="b">`, fill("[name=memo]", 0, "m") + fill("[name=other]", 0, "o"), `<form id="a" action="/a"></form><form id="b" action="/b"></form><input name="memo" form="b"><input name="other" form="b">`, "", " memo=&other=", "", "memo" + newTarget},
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
		rf := func(class string) func() string {
			return func() string {
				n := renders.Add(1)
				return fmt.Sprintf(`<form id="zone"%s><input name="at" value="time %d" readonly><input name="ref" value="ref %d"><textarea name="log">log %d</textarea><textarea name="body"></textarea></form>`, class, n, n, n)
			}
		}
		b := firstBuild()
		b.raw = rf("")
		s := newSwapSite(t, b)
		s.js(hearWarnings + fill("[name=ref]", 0, "mine") + fill("[name=body]", 0, "hello"))
		b.raw = rf(` class="wide"`)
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
		s.js(hearWarnings + fill("#zone textarea", 0, "hello"))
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
		s.js(hearWarnings + fmt.Sprintf(`document.querySelector('#zone').innerHTML = %q;`, reply("8")) + fill("textarea", 0, "for 8"))
		b.raw = region("9")
		s.swapTo(b)
		s.want(sent, "to=9&body=")
		s.want(`window.__warned || ''`, saysDropped+"body")
	})
}

func TestHotSwapDrawsAnotherRecordAnew(t *testing.T) {
	t.Parallel()
	const js = `window.__extra = 1; window.__log = []; for (const b of document.querySelectorAll('.del')) { const id = b.closest('li').dataset.id; b.addEventListener('click', () => window.__log.push(id)); }`
	const clicks = `(() => { window.__log = []; return [...document.querySelectorAll('#zone li')].map((l) => { const n = window.__log.length; l.querySelector('.del').click(); return l.querySelector('span').textContent + ':' + (window.__log[n] || ''); }).join(); })()`
	list := func(more string, names ...string) func() string {
		return fixed(`<ul id="zone">` + repeated(replacer(`<li data-id="%"><span>%</span><button type="button" class="del">Delete</button>`+more+`</li>`), names...) + `</ul>`)
	}
	colorSize := func(a, b string) func() string {
		return fixed(strings.NewReplacer("ID0", a, "ID1", b).Replace(`<div id="zone"><ul><li data-id="ID0"><span>x</span><button type="button" class="del">Delete</button><input name="color"></li><li data-id="ID1"><span>y</span><button type="button" class="del">Delete</button><input name="size"></li></ul></div>`))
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

func TestHotSwapTellsAChangeFromAnotherRender(t *testing.T) {
	t.Parallel()
	const card, void, differ = `document.querySelector('.card').innerHTML`, `<a href="/void/NUM">Void</a>`, "two renders of the last build differ in"
	in := func(n int, vals ...string) func(*swapBuild) {
		return func(b *swapBuild) {
			i := -1
			b.raw = func() string { i++; return vals[min(i, n)%len(vals)] }
		}
	}
	inv := func(key, id, more string) string {
		return strings.NewReplacer("KEY", key, "NUM", id).Replace(`<section class="card" id="KEY"><h2>New</h2>` + more + `</section>`)
	}
	prod := func(n, room, more string) string {
		return `<section class="card"><h2>` + n + `</h2><img alt="" src="/` + room + `.png">` + more + `</section>`
	}
	face := func(n, more string) string {
		return `<section class="card"><i style="background-image:url(/face/` + n + `.png)"></i>` + more + `</section>`
	}
	runSwapCases(t, []swapCase{
		{"a record known by a key with a number", in(1, inv("INV-41", "41", ""), inv("INV-42", "42", "")), "", markup(inv("INV-42", "42", void)), differ, nil},
		{"a record known by a number", in(9, inv("41", "41", ""), inv("42", "42", ""), inv("43", "43", "")), "", markup(inv("42", "42", void)), differ, nil},
		{"a record known by an id that its heading repeats", in(1, inv("order-12", "12", "<b>order-12</b>"), inv("order-13", "13", "<b>order-13</b>")), "", markup(inv("order-13", "13", "<b>order-13</b>"+void)), differ, nil},
		{"a record known by a name in its id", in(1, inv("user-ann", "", ""), inv("user-yan", "", "")), "", markup(inv("user-yan", "yan", void)), differ, nil},
		{"a record known by its picture", in(1, face("ann", ""), face("bob", "")), "", markup(face("bob", `<a href="/delete/bob">x</a>`)), differ, nil},
		{"a random record", in(9, prod("lamp", "home", ""), prod("chair", "kitchen", ""), prod("rug", "hall", "")), "", markup(prod("chair", "kitchen", `<a href="/buy/chair">Buy</a>`)), "", wmap(card, `<h2>chair</h2><img alt="" src="/kitchen.png"><a href="/buy/chair">Buy</a>`)},
		{"an id every render counts", in(9, inv("tip-1", "", ""), inv("tip-2", "", ""), inv("tip-3", "", "")), "", markup(inv("tip-9", "", "<b>x</b>")), "", wmap(card, "<h2>New</h2><b>x</b>")},
	})
}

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
	runSwapCases(t, []swapCase{{"tip-900", page("tip-900"), "", page("tip-901"), "", wmap(`document.querySelector('.card').id`, "tip-901")}})
}

func TestHotSwapRightAfterTheLoadOfAClock(t *testing.T) {
	t.Parallel()
	var ticks atomic.Int64
	b := firstBuild()
	b.raw = func() string { return fmt.Sprintf(`<p>It is second %d</p>`, ticks.Add(1)) }
	s := newSwapSite(t, b)
	s.do("load again", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")), chromedp.Evaluate[chromedp.Void](`window.__kept = true`), chromedp.Sleep(400*time.Millisecond))
	s.want(`window.__gofastrLiveReload.ready`, "false")
	b.greeting = "edited"
	s.swapTo(b)
	s.want(greetText, "edited")
}

func TestHotSwapShowsWhatALoadWould(t *testing.T) {
	t.Parallel()
	const inner = `document.querySelector('#zone').innerHTML`
	polled := func(s string) func(*swapBuild) {
		return markup(`<div id="zone" data-cui-poll="60s" data-cui-poll-src="/feed">` + s + `</div>`)
	}
	const ann, yan = `<h2 id="who">ann</h2><p id="does"></p>`, `const h = document.createElement('h2'); h.textContent = 'yan'; document.querySelector('#who').replaceWith(h);`
	runSwapCases(t, []swapCase{
		{"markup that the edit escapes", zoned(`<p><b>Hi</b></p>`), "", zoned(`<p>&lt;b&gt;Hi&lt;/b&gt;</p>`), "", wmap(inner, `<p>&lt;b&gt;Hi&lt;/b&gt;</p>`)},
		{"text that the edit turns into markup", zoned(`<p>&lt;b&gt;Hi&lt;/b&gt;</p>`), "", zoned(`<p><b>Hi</b></p>`), "", wmap(inner, `<p><b>Hi</b></p>`)},
		{"an edit beside a noscript", zoned(`<noscript><p>Turn on scripts</p></noscript><i>x</i>`), "", zoned(`<noscript><p>Turn on scripts</p></noscript><i>y</i>`), "", wmap(texts("#zone i"), "y")},
		{"the source of a video", zoned(`<video><source src="/a.mp4"></video>`), "", zoned(`<video><source src="/b.mp4"></video>`), "", wmap(`document.querySelector('video').currentSrc.split('/').pop()`, "b.mp4")},
		{"a row the page hid, wired differently", zoned(`<ul><li data-cui-rpc="/a/1">ann</li><li data-cui-rpc="/a/2">bob</li></ul>`), `document.querySelector('#zone li').hidden = true;`, zoned(`<ul><li data-cui-rpc="/b/1">ann</li><li data-cui-rpc="/b/2">bob</li></ul>`), "", wmap(`document.querySelector('#zone li').hidden + document.querySelector('#zone li').getAttribute('data-cui-rpc')`, "true/b/1")},
		{"a heading the page replaced outside main", func(b *swapBuild) { b.head = ann }, yan, func(b *swapBuild) { b.head = strings.Replace(ann, "</p>", `<a href="/delete/ann">x</a></p>`, 1) }, "the page has changed body", nil},
		{"a picture the page moved to another slot", zoned(`<p><img alt="ann"></p><p id="two"></p>`), `document.querySelector('#two').append(document.querySelector('#zone img'));`, zoned(`<p><img alt="ann"><a href="/delete/ann">x</a></p><p id="two"></p>`), "the page has changed p", nil},
		{"a picture the page moved, an edit where it went", zoned(`<p><img alt="ann"></p><p id="two"></p>`), `document.querySelector('#two').append(document.querySelector('#zone img'));`, zoned(`<p><img alt="ann"></p><p id="two"><a href="/invite">+</a></p>`), "the page has changed p", nil},
		{"a poster the page changed", zoned(`<video poster="data:,ann"></video><p></p>`), `document.querySelector('video').poster = 'data:,yan';`, zoned(`<video poster="data:,ann"></video><p><a href="/delete/ann">x</a></p>`), "the page has changed video", nil},
		{"a picture the page changed by its srcset", zoned(`<img alt="" srcset="data:,ann 1x"><p></p>`), `document.querySelector('#zone img').srcset = 'data:,yan 1x';`, zoned(`<img alt="" srcset="data:,ann 1x"><p><a href="/delete/ann">x</a></p>`), "the page has changed img", nil},
		{"an object the page changed", zoned(`<object data="data:,ann"></object><p></p>`), `document.querySelector('object').data = 'data:,yan';`, zoned(`<object data="data:,ann"></object><p><a href="/delete/ann">x</a></p>`), "the page has changed object", nil},
		{"an open dialog in a region that polled", polled(`<p>1</p><dialog>Sure?</dialog>`), `document.querySelector('#zone p').textContent = '2'; document.querySelector('#zone dialog').showModal();`, polled(`<p>1!</p><dialog>Sure?</dialog>`), "an open dialog or popover is inside what the edit replaces", nil},
		{"an edit beside what the user wrote", zoned(`<div contenteditable></div><i>x</i>`), `document.querySelector('[contenteditable]').textContent = 'a note';`, zoned(`<div contenteditable></div><i>y</i>`), "", wmap(texts("#zone > *"), "a note,y")},
	})
	t.Run("a poll that had ended", func(t *testing.T) {
		job := func(w string) func() string {
			return fixed(`<div id="zone" data-cui-poll="5s" data-cui-poll-src="/job"><p>` + w + `</p></div>`)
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
		{"a tab before it", tabs("A", "B"), openB, tabs("A", "X", "B"), "", wmap(shown, "pane B")},
		{"a tab before it goes", tabs("X", "A", "B", "C"), openB, tabs("A", "B", "C"), "", wmap(shown, "pane B")},
		{"it goes", tabs("A", "B"), openB, tabs("A"), "", wmap(shown, "pane A")},
		{"the strip is wrapped", tabs("A", "B"), openB, func(b *swapBuild) { tabs("X", "A", "B")(b); b.raw = fixed("<section>" + b.raw() + "</section>") }, "", wmap(shown, "pane B")},
		{"it gets another label", tabs("A", "B"), openB, tabs("A", "Bee"), "", wmap(shown, "pane Bee")},
	})
}

func TestHotSwapBesideAComponentInUse(t *testing.T) {
	t.Parallel()
	const pickFile = `const d = new DataTransfer(); d.items.add(new File(['x'], 'cv.png', { type: 'image/png' })); const f = document.querySelector('[type=file]'); f.files = d.files; f.dispatchEvent(new Event('change', { bubbles: true }));`
	const fileWant = `document.querySelector('[type=file]').files.length + document.querySelector('[data-hui-drop-list]').textContent`
	for name, tc := range map[string]struct {
		el                  render.HTML
		script, ready, want string
	}{
		"a picked file":         {ui.FileUpload(ui.FileUploadConfig{Name: "cv", Label: "CV"}), pickFile, `document.querySelector('[data-hui-drop-list] li')`, fileWant},
		"a dropped file":        {ui.FileDropzone(ui.FileDropzoneConfig{Name: "cv", Label: "CV"}), pickFile, `document.querySelector('[data-hui-drop-list] li')`, fileWant},
		"a password that shows": {ui.PasswordInput(ui.PasswordInputConfig{Name: "pw", ID: "pw"}), `document.querySelector('[name=pw]').value = 'x'; document.querySelector('[data-hui-reveal]').click();`, `document.querySelector('[name=pw]').type === 'text'`, `document.querySelector('[name=pw]').value + document.querySelector('[name=pw]').type`},
		"a new tag":             {ui.TagInput(ui.TagInputConfig{Name: "tags", Label: "Tags"}), `const i = document.querySelector('[data-hui-tag-input-field]'); i.focus(); i.value = 'red'; i.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true, cancelable: true }));`, `document.querySelector('[data-hui-tag-input-list] li')`, `document.querySelector('[data-hui-tag-input-list]').textContent`},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(string(tc.el) + `<i id="old">x</i>`)
			s := newSwapSite(t, b)
			s.sleep(700)
			s.js(`(() => { ` + tc.script + ` })()`)
			s.wait(tc.ready)
			was := s.eval(tc.want)
			b.raw = fixed(string(tc.el) + `<i id="old">y</i>`)
			s.swapTo(b)
			s.want(texts("#old"), "y")
			s.want(tc.want, was)
		})
	}
}

// --- Fields, nested parts, and record identity ---

func TestHotSwapKeepsTextUnderItsName(t *testing.T) {
	t.Parallel()
	const values = `[...document.querySelectorAll('#zone input')].map((x) => x.name + '=' + x.value).join()`
	form, phone := replacer(`<form>%</form>`), replacer(`<input name="%" placeholder="Phone">`)
	runTypedCases(t, []typedCase{
		{"the first of two fields that went", form(`<input name="first"><input name="last">`), fill("#zone input", 0, "Ann"), form(`<input name="last">`), values, "last=", saysDropped + "first", ""},
		{"a field in front that took the name", form(`<p><input name="work"></p>`), fill("#zone input", 0, "a@work"), form(`<p><input name="home"><input name="work"></p>`), values, "home=,work=a@work", "", ""},
		{"a field that took the name of the next", form(phone("home") + phone("work")), fill("#zone input", 0, "555"), form(phone("work") + phone("cell")), values, "work=,cell=", "", "home" + newField},
		{"a field whose name one before it took", form(phone("home")), fill("#zone input", 0, "555"), form(phone("cell") + phone("home")), values, "cell=,home=555", "", ""},
		{"a field whose name one in a new box took", form(`<p>` + phone("home") + `</p>`), fill("#zone input", 0, "555"), form(`<p>` + phone("cell") + `</p><div>` + phone("home") + `</div>`), values, "cell=,home=", "", "home" + newField},
		{"two fields that swapped names", form(phone("home") + phone("work")), fill("#zone input", 0, "555"), form(phone("work") + phone("home")), values, "work=,home=", "", "home" + newField},
		{"another name in place", form(phone("home")), fill("#zone input", 0, "555"), form(phone("private")), values, "private=555", "", ""},
	})
}

func TestHotSwapReloadsForTextThatMeantAnother(t *testing.T) {
	t.Parallel()
	form := replacer(`<form>%</form>`)
	who := func(chosen string) string {
		return `<select name="to">` + repeated(func(v string) string {
			if v == chosen {
				return `<option selected>` + v + `</option>`
			}
			return `<option>` + v + `</option>`
		}, "ann", "bob") + `</select>`
	}
	const body = `<textarea name="body"></textarea>`
	hello := fill("textarea", 0, "hello")
	rows := func(names ...string) string {
		return form(repeated(replacer(`<div class="row"><b>%</b><input name="who" value="%"><textarea name="body"></textarea></div>`), names...))
	}
	runTypedCases(t, []typedCase{
		{"a number in its name", form(`<textarea name="reply[12]" placeholder="Reply"></textarea>`), hello, form(`<textarea name="reply[13]" placeholder="Reply"></textarea>`), "", "reply%5B13%5D=", "", "reply[12]" + newAbout},
		{"a number in its id", form(`<textarea id="reply-12" name="reply" placeholder="Reply"></textarea>`), hello, form(`<textarea id="reply-13" name="reply" placeholder="Reply"></textarea>`), "", "reply=", "", "reply" + newAbout},
		{"another choice from the server", form(who("ann") + body), hello, form(who("bob") + body), "", "to=bob&body=", "", "body" + newTarget},
		{"another choice of several from the server", form(`<select name="to" multiple><option selected>ann</option><option>bob</option><option selected>cid</option></select>` + body), hello, form(`<select name="to" multiple><option>ann</option><option selected>bob</option><option selected>cid</option></select>` + body), "", "to=bob&to=cid&body=", "", "body" + newTarget},
		{"another subject from the server", form(`<input name="re" value="ann">` + body), hello, form(`<input name="re" value="bob">` + body), "", "re=bob&body=", "", "body" + newTarget},
		{"another box ticked by the server", form(`<input type="checkbox" name="all">` + body), hello, form(`<input type="checkbox" name="all" checked>` + body), "", "all=on&body=", "", "body" + newTarget},
		{"one more choice", form(who("ann") + body), hello, form(strings.Replace(who("ann"), "</select>", "<option>cid</option></select>", 1) + body), "", "to=ann&body=hello", "", ""},
		{"one more field, and one that went", form(`<input name="re" value="ann">` + body), hello, form(`<input name="cc" value="bob">` + body), "", "cc=bob&body=hello", "", ""},
		{"a row before it for another record", rows("ann", "bob"), fill("textarea", 1, "for bob"), rows("dee", "bob"), "", "who=dee&body=&who=bob&body=for+bob", "", ""},
	})
	const editor, text = `<div id="ed" contenteditable></div>`, `document.querySelector('#ed').textContent`
	write := `document.querySelector('#ed').innerHTML = '<b>hello</b>';`
	runSwapCases(t, []swapCase{
		{"formatted text under another number", zoned(`<h2>Ticket 12</h2>` + editor), write, zoned(`<h2>Ticket 13</h2>` + editor), "the page has changed what is inside div#ed, and the page around it is about something else now", wmap(text, "")},
		{"formatted text beside another word", zoned(`<h2>Ticket 12</h2>` + editor), write, zoned(`<h2>Ticket 12, late</h2>` + editor), "", wmap(text, "hello")},
		{"a field that a script added", zoned(`<form id="f" action="/t/7"></form>`), `document.querySelector('#f').insertAdjacentHTML('beforeend', '<input name="tag" value="red">');`, zoned(`<form id="f" action="/t/8"></form>`), "the page has changed what is inside form#f, and the edit changes what it sends, or where", wmap(sent, "")},
	})
}

func TestHotSwapKeepsTextInABoxThatEveryRenderDraws(t *testing.T) {
	t.Parallel()
	devEnv(t)
	for _, attr := range []string{"data-render", "id"} {
		t.Run(attr, func(t *testing.T) {
			var n atomic.Int64
			page := func(word string) func() string {
				return func() string {
					i := n.Add(1)
					return fmt.Sprintf(`<div id="zone"><p>%s</p><div %s="r%dx%d"><input name="nm"></div></div>`, word, attr, i, i*7919)
				}
			}
			b := firstBuild()
			b.raw = page("one")
			s := newSwapSite(t, b)
			s.js(fill("#zone input", 0, "typed") + "undefined")
			b.raw = page("two")
			s.swapTo(b)
			s.want(`document.querySelector('#zone input').value + document.querySelector('#zone p').textContent`, "typedtwo")
		})
	}
}

func TestHotSwapReloadsForWhatAScriptPutThere(t *testing.T) {
	t.Parallel()
	poll := replacer(`<div id="part" data-cui-poll="60s" data-cui-poll-src="/feed">%</div>`)
	pane := replacer(`<h3>ann</h3><form><input type="hidden" name="id" value="ann"><textarea name="reply"></textarea>%</form>`)
	link := replacer(`<p>%<a href="/u/ann">ann</a><i>zoe</i></p>`)
	const bob, out = `document.querySelector('#part h3').textContent = 'bob'; document.querySelector('[name=id]').value = 'bob';`, `document.querySelector('#zone p a').remove();`
	runSwapCases(t, []swapCase{
		{"another record with a reply in a polled region", zoned(poll(pane(""))), bob + fill("textarea", 0, "for bob"), zoned(poll(pane("<b>new</b>"))), "the page has changed ", wmap(sent, "id=ann&reply=")},
		{"another record in a polled region", zoned(poll(`<h3>ann</h3>`)), `document.querySelector('#part h3').textContent = 'bob';`, zoned(poll(`<h3>ann</h3><b>new</b>`)), "", wmap(texts("#part"), "annnew")},
		{"text before what a script took out", zoned(link("")), out, zoned(link("Overdue: ")), "the page has changed p", wmap(texts("#zone p"), "Overdue: annzoe")},
		{"a line break before what a script took out", zoned(link("")), out, zoned(link("\n")), "", wmap(`document.querySelector('#zone p').textContent.trim()`, "zoe")},
	})
	t.Run("the save after one that a region showed already", func(t *testing.T) {
		devEnv(t)
		page := func(more string) func() string {
			return fixed(`<div id="who" data-cui-poll="60s" data-cui-poll-src="/who"><h2>ann</h2></div><div id="acts" data-cui-poll="60s" data-cui-poll-src="/acts"><button>Follow</button>` + more + `</div>`)
		}
		b := firstBuild()
		b.raw = page("")
		s := newSwapSite(t, b)
		s.js(`document.querySelector('#who h2').textContent = 'yan'; document.querySelector('#acts').innerHTML = '<button>Follow</button><b>new</b>';`)
		b.raw = page("<b>new</b>")
		s.swapTo(b)
		b.raw = page("<b>new</b>" + deleteAnn)
		s.reloadTo(b, "the page has changed div#who")
		s.want(`document.querySelector('#who').textContent + document.querySelector('#acts a').getAttribute('href')`, "ann/delete/ann")
	})
}

func TestHotSwapFollowsACountedIDInAnAttributeOfTheApp(t *testing.T) {
	t.Parallel()
	devEnv(t)
	for name, attr := range map[string]string{"an id": `data-dialog="%s"`, "a selector": `data-target="#%s"`} {
		t.Run(name, func(t *testing.T) {
			var n atomic.Int64
			n.Store(1)
			page := func(word string) func() string {
				return func() string {
					buttons, dialogs := "", ""
					for _, who := range []string{"ann", "bob"} {
						id := fmt.Sprint("ask-", n.Add(1))
						buttons += `<button class="ask" ` + fmt.Sprintf(attr, id) + `>` + who + `</button>`
						dialogs += `<div id="` + id + `">Delete ` + who + `?</div>`
					}
					return `<div id="zone"><p>` + word + `</p>` + buttons + dialogs + `</div>`
				}
			}
			b := firstBuild()
			b.raw = page("one")
			s := newSwapSite(t, b)
			b.raw = page("two")
			n.Store(0)
			s.swapTo(b)
			s.want(`[...document.querySelectorAll('.ask')].map((b) => document.getElementById((b.dataset.dialog || b.dataset.target).replace('#', ''))?.textContent).join()`, "Delete ann?,Delete bob?")
			s.want(`document.querySelector('#zone p').textContent`, "two")
		})
	}
}

func TestHotSwapKeepsTextInPartsWithinParts(t *testing.T) {
	t.Parallel()
	const inCards = `[...document.querySelectorAll('#zone input')].map((x) => x.closest('.card').querySelector('h2, h3').textContent + ' ' + (x.closest('.line')?.firstChild.data.trim() || x.name) + '=' + x.value).filter((s) => !s.endsWith('=')).join()`
	card := replacer(`<div class="card"><h3>%</h3><div class="field"><label>Qty <input name="qty"></label></div><div class="field"><label>Note <input name="note"></label></div></div>`)
	bare := replacer(`<div class="card"><h3>%</h3><label>Qty <input name="qty"></label><label>Note <input name="note"></label></div>`)
	uiCards := func(names ...string) string {
		var out strings.Builder
		for i, n := range names {
			out.WriteString(`<div class="card">` + string(ui.Card(ui.CardConfig{Heading: n},
				ui.TextField(ui.TextFieldConfig{Name: "qty", ID: fmt.Sprintf("qty-%d", i), Label: "QTY"}),
				ui.TextField(ui.TextFieldConfig{Name: "note", ID: fmt.Sprintf("note-%d", i), Label: "NOTE"}),
			)) + `</div>`)
		}
		return out.String()
	}
	product := func(ctag, line, more, name string, sizes ...string) string {
		lines := repeated(replacer(`<`+line+` class="line">% <label>Qty <input name="qty"></label>`+more+`</`+line+`>`), sizes...)
		if line == "li" {
			lines = `<ul>` + lines + `</ul>`
		}
		return `<` + ctag + ` class="card"><h3>` + name + `</h3>` + lines + `</` + ctag + `>`
	}
	section := func(tag, name string, fields ...string) string {
		return `<` + tag + ` class="card"><h3>` + name + `</h3>` + repeated(replacer(`<p><label>% <input name="%"></label></p>`), fields...) + `</` + tag + `>`
	}
	const button = `<button type="button">Go</button>`
	bobs, coats := fill("#zone input", 2, "bobs"), fill("#zone input", 2, "12")
	runTypedCases(t, []typedCase{
		{"another record", repeated(card, "ann", "bob"), bobs, repeated(card, "ann", "dee"), inCards, "", saysDropped + "qty", ""},
		{"one more record, and the last one gone", repeated(card, "ann", "bob"), bobs, repeated(card, "cid", "ann"), inCards, "", saysDropped + "qty", ""},
		{"another record in a card of the library", uiCards("ann", "bob"), bobs, uiCards("ann", "dee"), inCards, "", saysDropped + "qty", ""},
		{"one more record above", repeated(card, "ann", "bob"), bobs, repeated(card, "cid", "ann", "bob"), inCards, "bob qty=bobs", "", ""},
		{"fields without their box", repeated(card, "ann", "bob"), bobs, repeated(bare, "bob", "ann"), inCards, "bob qty=bobs", "", ""},
		{"the box of a lone field", `<form><div class="field"><label>Mail <input name="mail"></label></div><div class="field"><label>City <input name="city"></label></div></form>`, fill("#zone input", 0, "a@b.c"), `<form><label>Mail <input name="mail"></label><label>City <input name="city"></label></form>`, "", "mail=a%40b.c&city=", "", ""},
		{"another product with the same sizes", product("li", "li", "", "Shirt", "small", "large") + product("li", "li", "", "Coat", "small", "large"), coats, product("li", "li", "", "Shirt", "small", "large") + product("li", "li", "", "Hat", "small", "large"), inCards, "", saysDropped + "qty", ""},
		{"a size more in one product, and an edit to each line", product("div", "div", button, "Shirt", "small") + product("div", "div", button, "Coat", "large", "small", "wide"), coats, product("div", "div", "", "Shirt", "medium", "small") + product("div", "div", "", "Coat", "wide", "small", "large"), inCards, "Coat small=12", "", ""},
		{"a new product before one that lost a size", product("section", "li", "", "Coat", "small", "large", "wide"), fill("#zone input", 0, "12"), product("section", "li", "", "Hat", "medium", "small") + product("section", "li", "", "Coat", "large", "wide"), inCards, "", saysDropped + "qty", ""},
		{"a lone row that went", `<ul><li><b>ann</b> <label>Qty <input name="q"></label></li></ul>`, fill("#zone input", 0, "anns"), `<div><b>bob</b> <label>Qty <input name="q"></label></div>`, `document.querySelector('#zone input').value`, "", saysDropped + "q", ""},
		{"a label that was in a lone row", `<ul><li>Note <input name="q"></li></ul>`, fill("#zone input", 0, "hello"), `<div>Note <input name="q"></div>`, `document.querySelector('#zone input').value`, "hello", "", ""},
		{"one more section, and fields in another order", section("section", "Home", "street", "city", "zip"), fill("#zone input", 0, "1 Elm"), section("section", "Home", "city", "street", "zip") + section("section", "Work", "city", "street", "zip"), inCards, "Home street=1 Elm", "", ""},
		{"one more form, and fields in another order", section("form", "Home", "street", "city", "zip"), fill("#zone input", 0, "1 Elm"), section("form", "Home", "city", "street", "zip") + section("form", "Work", "city", "street", "zip"), inCards, "Home street=1 Elm", "", ""},
	})
}

func TestHotSwapKeepsTextInTheRowsOfARecord(t *testing.T) {
	t.Parallel()
	const show = `(() => { let who = ''; return [...document.querySelectorAll('#zone tr')].map((r) => { who = r.querySelector('b')?.textContent || who; return [...r.querySelectorAll('input')].filter((x) => x.value).map((x) => who + '=' + x.value).join(); }).filter(Boolean).join(); })()`
	table := func(rows string) string { return `<table>` + rows + `</table>` }
	each := func(tpl string, names ...string) string {
		var out strings.Builder
		for i, n := range names {
			out.WriteString(strings.NewReplacer("%", n, "@", fmt.Sprint(i)).Replace(tpl))
		}
		return table(out.String())
	}
	const (
		head     = `<tr><td><b>%</b></td></tr>`
		numbers  = head + `<tr><td><input name="lines[@].qty" id="qty-@"></td></tr>`
		again    = head + `<tr><td><input name="qty" aria-label="Quantity for %"></td></tr>`
		twice    = head + `<tr><td><input name="hours"></td></tr><tr><td><input name="hours"></td></tr>`
		plain    = head + `<tr><td><input name="qty"></td></tr>`
		edited   = head + `<tr><td><i>new</i><input name="qty"></td></tr>`
		row      = `<tr><td><b>%</b><input name="qty"></td></tr>`
		headings = `<tr><th><b>%</b></th></tr><tr><td><input name="qty"></td></tr>`
		open     = `<tr><th><b>ann</b></th><td>open</td></tr>`
		late     = `<tr><th><b>bob</b></th><td>open <i>late</i></td></tr>`
		note     = `<tr><td><input name="note"></td></tr>`
		headed   = `<tr><td><b>%</b></td><td><input name="lines[@].qty"></td></tr>`
	)
	cols := func(n string) string {
		return table(`<tr><th>` + n + `</th></tr><tr><td><input name="lines[0].qty"></td></tr><tr><td><input name="lines[1].qty"></td></tr><tr><td>Total <i>12</i></td></tr>`)
	}
	runTypedCases(t, []typedCase{
		{"names that are positions", each(numbers, "ann", "bob"), fill("#zone input", 1, "bobs"), each(numbers, "ann", "dee"), show, "", saysDropped + "lines[1].qty", ""},
		{"names that are positions, and an edit", each(numbers, "ann", "bob"), fill("#zone input", 1, "bobs"), strings.ReplaceAll(each(numbers, "ann", "bob"), "<input", "<i>new</i><input"), show, "bob=bobs", "", ""},
		{"a name in both rows", each(again, "ann", "bob"), fill("#zone input", 0, "anns"), each(again, "dee", "bob"), show, "", saysDropped + "qty", ""},
		{"a name in both rows, in another order", each(again, "ann", "bob"), fill("#zone input", 0, "anns"), each(again, "bob", "ann"), show, "ann=anns", "", ""},
		{"two rows that are alike", each(twice, "Mon", "Tue"), fill("#zone input", 2, "1") + fill("#zone input", 3, "2"), each(twice, "Mon", "Wed"), show, "", saysDropped + "hours, hours", ""},
		{"two rows that are alike, a day later", each(twice, "Mon", "Tue"), fill("#zone input", 2, "1") + fill("#zone input", 3, "2"), each(twice, "Tue", "Wed"), show, "Tue=1,Tue=2", "", ""},
		{"a name that is part of another", each(plain, "cid", "ray", "bob ray"), fill("#zone input", 1, "rays"), each(edited, "cid", "bob", "bob ray"), show, "", saysDropped + "qty", ""},
		{"a name that two records have", each(row, "ann", "ann", "bob"), fill("#zone input", 0, "anns"), each(row, "dee", "dee", "bob"), show, "", saysDropped + "qty", ""},
		{"a name that two records keep", each(row, "ann", "ann", "bob"), fill("#zone input", 1, "anns"), each(row, "ann", "ann", "bob", "cid"), show, "ann=anns", "", ""},
		{"a row renamed to a part of its name", each(headed, "Lamp XL", "Chair"), fill("#zone input", 0, "xl"), each(headed, "Lamp", "Chair"), show, "", saysDropped + "lines[0].qty", ""},
		{"a row whose new record names the last one", each(row, "ann", "cid"), fill("#zone input", 0, "anns"), each(row, "bob, reports to ann", "cid"), show, "", saysDropped + "qty", ""},
		{"headings of records as rows", each(headings, "ann", "bob"), fill("#zone input", 0, "anns"), each(headings, "dee", "bob"), show, "", saysDropped + "qty", ""},
		{"headings of records that are built unlike", table(open + note + late + note), fill("#zone input", 0, "anns"), table(strings.Replace(open, "ann", "dee", 1) + note + late + note), show, "", saysDropped + "note", ""},
		{"a row after another that has a badge", table(`<tr><td><b>ann</b><input name="qty"></td></tr><tr><td><b>bob</b><i>new</i><input name="qty"></td></tr>`), fill("#zone input", 1, "bobs"), table(`<tr><td><b>dee</b><input name="qty"></td></tr><tr><td><b>bob</b><i>new</i><input name="qty"></td></tr><tr><td><b>cid</b><input name="qty"></td></tr>`), show, "bob=bobs", "", ""},
		{"another column heading", cols("Count"), fill("#zone input", 0, "5"), cols("Quantity"), `document.querySelector('#zone input').value`, "5", "", ""},
	})
}

func TestHotSwapTellsCardsOfAnySizeApart(t *testing.T) {
	t.Parallel()
	const js = `window.__extra = 1; window.__log = []; for (const b of document.querySelectorAll('.del')) { const id = b.dataset.id; b.addEventListener('click', () => window.__log.push(id)); }`
	const show = `[...document.querySelectorAll('#zone .ticket')].map((c) => { window.__log = []; c.querySelector('.del').click(); return c.querySelector('h3').textContent + ':' + c.querySelector('textarea').value + ':' + window.__log; }).join()`
	card := func(who string, comments int, more string) string {
		return `<div class="ticket"><h3>` + who + `</h3><ul>` + strings.Repeat(`<li>a comment</li>`, comments) + `</ul><label>Reply <textarea name="reply"` + more + `></textarea></label><button type="button" class="del" data-id="` + who + `">Close</button></div>`
	}
	for name, tc := range map[string]struct{ next, want string }{
		"in another order": {card("bob", 0, ` rows="4"`) + card("ann", 12, ` rows="4"`), "bob:for bob:bob,ann:for ann:"},
		"another record":   {card("ann", 12, "") + card("cid", 0, ""), "ann:for ann:ann,cid::"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.js, b.raw = js, fixed(`<div id="zone">`+card("ann", 12, "")+card("bob", 0, "")+`</div>`)
			s := newSwapSite(t, b)
			s.js(fill("#zone textarea", 0, "for ann") + fill("#zone textarea", 1, "for bob"))
			b.raw = fixed(`<div id="zone">` + tc.next + `</div>`)
			s.swapTo(b)
			s.want(show, tc.want)
		})
	}
	for name, tc := range map[string]struct{ first, next string }{
		"a key that every render draws anew": {`<button data-key="k%[1]dx">%[2]s one</button><button data-key="k%[1]dy">%[2]s two</button>`, ""},
		"another key on what stands alone":   {`<section data-key="x"><button>%[2]s one</button><button>%[2]s two</button></section>`, `<section data-key="y"><button>%[2]s one</button><button>%[2]s two</button></section>`},
		"a key that the edit adds":           {`<button>%[2]s one</button><button>%[2]s two</button>`, `<button data-key="x">%[2]s one</button><button data-key="y">%[2]s two</button>`},
	} {
		t.Run(name, func(t *testing.T) {
			var renders atomic.Int64
			page := func(btns, word string) func() string {
				return func() string {
					return fmt.Sprintf(`<div id="zone">`+btns+`</div><!--%[1]d %[2]s-->`, renders.Add(1)*7919, word)
				}
			}
			b := firstBuild()
			b.raw = page(tc.first, "Save")
			s := newSwapSite(t, b)
			s.js(`window.__buttons = [...document.querySelectorAll('#zone button')]; undefined`)
			b.raw = page(cmp.Or(tc.next, tc.first), "Store")
			s.swapTo(b)
			s.want(`window.__buttons.map((x) => x.isConnected + x.textContent).join()`, "trueStore one,trueStore two")
		})
	}
	const clicks = `[...document.querySelectorAll('#zone .del')].map((b) => { window.__log = []; b.click(); return b.textContent + ':' + window.__log; }).join()`
	buttons := func(word string, names ...string) func() string {
		return fixed(`<div id="zone">` + repeated(replacer(`<button type="button" class="del" data-id="%">`+word+` %</button>`), names...) + `</div>`)
	}
	for name, tc := range map[string]struct {
		next func() string
		want string
	}{
		"a button for another record":          {buttons("Delete", "ann", "bob", "dee"), "Delete ann:ann,Delete bob:bob,Delete dee:"},
		"one button less, and an edit to each": {buttons("Remove", "bob", "cid"), "Remove bob:bob,Remove cid:cid"},
		"another word on the same three":       {buttons("Remove", "ann", "bob", "cid"), "Remove ann:ann,Remove bob:bob,Remove cid:cid"},
		"one button left, for another record":  {buttons("Delete", "dee"), "Delete dee:"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.js, b.raw = js, buttons("Delete", "ann", "bob", "cid")
			s := newSwapSite(t, b)
			b.raw = tc.next
			s.swapTo(b)
			s.want(clicks, tc.want)
		})
	}
}

func TestHotSwapReadsWhoAPartIsAbout(t *testing.T) {
	t.Parallel()
	const acts, again = `<div id="acts" data-island="acts"><button>Follow</button>%</div>`, `document.querySelector('#acts').innerHTML = '<button>Follow</button>';`
	refill := func(inner string) string { return fmt.Sprintf(`document.querySelector('#who').innerHTML = %q;`, inner) }
	var cases []swapCase
	for _, c := range []struct{ name, who, script string }{
		{"a live region", `<div id="who" aria-live="polite"><h2>ann</h2></div>`, refill(`<h2>yan</h2>`)},
		{"an output", `<output id="who">ann</output>`, refill(`yan`)},
		{"a picture that shows a signal", `<img id="who" alt="ann" data-cui-signal="who" data-cui-signal-mode="attr" data-cui-signal-attr="alt">`, `window.__gofastr.setSignal('who', 'yan');`},
		{"a link that shows a signal", `<a id="who" href="/people/ann" data-cui-signal="who" data-cui-signal-mode="attr" data-cui-signal-attr="href">Profile</a>`, `window.__gofastr.setSignal('who', '/people/yan');`},
		{"a srcset in a region", `<div id="who" data-island="who"><img alt="" srcset="data:,ann 1x"></div>`, refill(`<img alt="" srcset="data:,yan 1x">`)},
		{"a poster in a region", `<div id="who" data-island="who"><video poster="data:,ann"></video></div>`, refill(`<video poster="data:,yan"></video>`)},
	} {
		cases = append(cases, swapCase{c.name, zoned(c.who + strings.Replace(acts, "%", "", 1)), c.script + again, zoned(c.who + strings.Replace(acts, "%", deleteAnn, 1)), "the page has changed ", nil})
	}
	const timer = `<p id="who" role="timer">1</p>`
	seeded := func(who string) string {
		return `<script type="application/json" id="gofastr-signals">{"who":"ann"}</script>` + who
	}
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
	inert := func(more string) string { return `<h2 id="who">ann</h2><template><b>x</b>` + more + `</template>` }
	runSwapCases(t, append(cases, []swapCase{
		{"a timer", zoned(timer + strings.Replace(acts, "%", "", 1)), refill("2") + again, zoned(timer + strings.Replace(acts, "%", deleteAnn, 1)), "", wmap(texts("#acts a"), "Delete")},
		{"a picture in a style", zoned(face("")), `document.querySelector('.face').style.backgroundImage = 'url(data:,yan)';`, zoned(face(deleteAnn)), "the page has changed i", nil},
		{"a picture that a script put in", zoned(`<img alt=""><b>x</b>`), `document.querySelector('#zone img').src = 'data:,yan';`, zoned(`<img alt=""><b>x</b>` + deleteAnn), "the page has changed img", nil},
		{"an address that a script put in", zoned(`<a>Profile</a><b>x</b>`), `document.querySelector('#zone a').href = '/people/yan';`, zoned(`<a>Profile</a><b>x</b>` + deleteAnn), "the page has changed a", nil},
		{"a key that a script changed", zoned(`<p data-user-id="ann">x</p><b>x</b>`), `document.querySelector('#zone p').dataset.userId = 'yan';`, zoned(`<p data-user-id="ann">x</p><b>x</b>` + deleteAnn), "the page has changed p", nil},
		{"a signal that shows another record on what the edit changes", zoned(seeded(`<a data-cui-signal="who">ann</a>`)), `window.__gofastr.setSignal('who', 'yan');`, zoned(seeded(`<a data-cui-signal="who" href="/delete/ann">ann</a>`)), "the page has changed a", nil},
		{"an element that a script moved into a dialog, for one it took out", zoned(dialog("")), `document.querySelector('#zoe').remove(); document.querySelector('dialog').prepend(document.querySelector('#yan'));`, zoned(dialog(`<a href="/delete/zoe">Delete</a>`)), "the page has changed dialog", nil},
		{"a term that a script took out", zoned(terms("")), `const d = document.querySelectorAll('dt')[1]; d.nextSibling.remove(); d.remove();`, zoned(terms(`<dd><a href="/delete/%">Delete</a></dd>`)), "the page has changed dl", nil},
		{"a row that a script took out", zoned(rows("")), `document.querySelector('.ann').remove();`, zoned(rows(`<tr><td><a href="/delete/%">Delete</a></td></tr>`)), "the page has changed tbody", nil},
		{"a template beside another record", zoned(inert("")), `document.querySelector('#who').textContent = 'yan';`, zoned(inert(deleteAnn)), "the page has changed h2#who", nil},
	}...))
}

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
		cases = append(cases, swapCase{name, func(b *swapBuild) { b.raw = afterTheLoad(page("ann", ""), page("yan", "")) }, "", markup(page("yan", `<a href="/delete/%">Delete</a>`)), "two renders of the last build differ in div#who", wmap(texts("#zone > *"), "yan,xDelete")})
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
		s.js(`history.back()`)
		s.wait(`document.querySelector('#who')?.textContent === 'ann'`)
		s.wait(`!window.__gofastrLiveReload.ready`)
		s.wait(`window.__gofastrLiveReload.ready`)
		b.raw = page(`<a href="/delete/%">Delete</a>`)
		s.reloadTo(b, "two renders of the last build differ in div#who")
		s.want(`document.querySelector('#zone a').getAttribute('href')`, "/delete/yan")
	})
}

func TestHotSwapHidesNoCountInWhatThePageSays(t *testing.T) {
	t.Parallel()
	pages := func() func(string) func(*swapBuild) {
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
		show := func(ns ...string) string { return repeated(replacer(tpl), ns...) }
		p1, p2 := pages(), pages()
		cases = append(cases,
			swapCase{name + " that the edit changes", p1(show("1")), "", p1(show("2")), "", wmap(`document.querySelector('#zone p').innerHTML`, show("2"))},
			swapCase{name + " that the edit brings", p2(""), "", p2(show("4", "5", "6")), "", wmap(`document.querySelector('#zone p').innerHTML`, show("4", "5", "6"))},
		)
	}
	runSwapCases(t, cases)
	t.Run("a field renamed after the edit that brought it", func(t *testing.T) {
		field := replacer(`<input id="order-%" name="order-%"><a href="/help/order-%">?</a>`)
		b, page := firstBuild(), pages()
		page("")(&b)
		s := newSwapSite(t, b)
		for _, id := range []string{"phone", "mobile"} {
			page(field(id))(&b)
			s.swapTo(b)
			s.want(`['id', 'name'].map((n) => document.querySelector('#zone input').getAttribute(n)).join() + document.querySelector('#zone a').getAttribute('href')`, "order-"+id+",order-"+id+"/help/order-"+id)
		}
	})
}

func TestHotSwapReloadsForWhatIsReadOnce(t *testing.T) {
	t.Parallel()
	plan := func(more string) func(*swapBuild) {
		return zoned(`<select name="plan"><option>free</option><option` + more + `>team</option></select>` + string(ui.ConditionalField(ui.ConditionalFieldConfig{WhenName: "plan", WhenValue: "team", Children: []render.HTML{render.Text("Seats")}})))
	}
	based := func(href string) func(*swapBuild) {
		return func(b *swapBuild) {
			b.head, b.raw = `<base href="`+href+`">`, fixed(`<a id="rel" href="more">more</a>`)
		}
	}
	worker := func(word string) func(*swapBuild) {
		return func(b *swapBuild) {
			b.head, b.files = `<script type="module" src="/w.js"></script>`, map[string]string{"/w.js": `new Worker('/job.js')`, "/job.js": `self.word = '` + word + `'`}
		}
	}
	runSwapCases(t, []swapCase{
		{"a choice that shows a part", plan(""), "", plan(" selected"), "the field plan, which shows or hides a part of the page, starts with another value", wmap(`document.querySelector('[data-hui-when]').checkVisibility()`, "true")},
		{"the base address", based("/x/"), "", based("/y/"), "the <base> of the page changed", wmap(`new URL(document.querySelector('#rel').href).pathname`, "/y/more")},
		{"a worker's script", worker("one"), `return new Promise((done) => setTimeout(done, 500));`, worker("two"), "/job.js changed", nil},
	})
	t.Run("not for a picture of a page the tab has left", func(t *testing.T) {
		b := firstBuild()
		b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), drawing("a")
		s := newSwapSite(t, b)
		s.wait(`performance.getEntriesByName(location.origin + '/pic.svg').length`)
		s.openOther(true)
		s.mark()
		b.mount, b.title = drawing("b"), "edited"
		s.swapTo(b)
	})
}

func TestReloadsEachAddressOnce(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.header = http.Header{"Cache-Control": {"private, max-age=60"}}
	s := newSwapSite(t, b)
	s.do("load other", chromedp.Evaluate[chromedp.Void](`location.href = '/other'`), chromedp.WaitReady(chromedp.CSS("#panel")))
	s.mark()
	b.greeting, b.js = "edited", "window.__extra = 2;"
	s.reloadTo(b, "changed")
	s.wait(`window.__gofastrLiveReload?.ready`)
	s.js(`setTimeout(() => history.back()); undefined`)
	s.wait(greetText + ` === 'edited'`)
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
	s.js(`setInterval(() => { const l = window.__gofastrLiveReload; if (l.waiting) window.__waited = true; else if (window.__waited) sessionStorage.setItem('early', document.querySelector('#greeting').textContent); }, 5); undefined`)
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.want(`String(sessionStorage.getItem('early'))`, "null")
	s.want(greetText, "edited")
}

// --- Stream, reconnect, and failure-panel E2E tests ---

func TestHotSwapFollowsARedirect(t *testing.T) {
	t.Parallel()
	away := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = fmt.Fprint(w, `<!doctype html><title>Away</title><p id="away">away</p>`)
	}))
	t.Cleanup(away.Close)
	b := firstBuild()
	s := newSwapSite(t, b)
	b.redirect = "/other"
	s.reloadTo(b, "the new build redirects this page or answers it with an error")
	s.want(`location.pathname`, "/other")
	b.redirect = ""
	s = newSwapSite(t, b)
	b.redirect = away.URL
	s.serve(b.handler(t))
	s.wait(`document.querySelector('#away')`)
}

func TestHotSwapSaysWhyItReloaded(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	var mu sync.Mutex
	var said []string
	err := chromedp.Listen(s.ctx, func(ev any) {
		if e, ok := ev.(*runtime.EventConsoleAPICalled); ok && len(e.Args) > 0 && strings.Contains(string(e.Args[0].Value), "reloaded the page") {
			mu.Lock()
			said = append(said, string(e.Args[0].Value))
			mu.Unlock()
		}
	})
	req(t, err == nil, "%v", err)
	next := b.handler(t)
	var asked atomic.Bool
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == manifest && !asked.Swap(true):
			w.WriteHeader(http.StatusInternalServerError)
		case r.URL.Path == "/":
			serveEdited(w, r, next, manifest+"?", manifest+"?edited&amp;")
		default:
			next.ServeHTTP(w, r)
		}
	}))
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.do("reload", chromedp.Reload(), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.wait(`window.__gofastrLiveReload?.ready`)
	s.want(`window.__gofastrLiveReload.reason`, "")
	mu.Lock()
	defer mu.Unlock()
	chk(t, slices.Equal(said, []string{`"[gofastr] reloaded the page: /__gofastr/manifest.js answered 500"`}), "said=%q", said)
}

func TestHotSwapReloadsAPageWithoutTheRuntime(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.mount = func(rt *router.Router) {
		rt.Get("/plain", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			_, _ = fmt.Fprint(w, `<!doctype html><html><head><title>Plain</title></head><body><p id="plain">plain</p></body></html>`)
		}))
	}
	s := newSwapSite(t, b)
	s.do("open plain", chromedp.Navigate(s.srv.URL+"/plain"), chromedp.WaitReady(chromedp.CSS("#plain")))
	s.wait(`window.__gofastrLiveReload?.build`)
	s.js(`window.__kept = true`)
	s.reloadTo(b, "this page does not run the GoFastr runtime")
}

func TestHotSwapAfterAnAddressChange(t *testing.T) {
	t.Parallel()
	const search = `history.replaceState(history.state, '', '?q=1')`
	b := firstBuild()
	s := newSwapSite(t, b)
	s.js(search)
	s.wait(`window.__gofastrLiveReload.ready`)
	b.greeting = "edited"
	s.swapTo(b)
	s.want(greetText+` + location.search`, "edited?q=1")

	b.head = `<script>Object.defineProperty(window, 'navigation', { value: undefined })</script>`
	s = newSwapSite(t, b)
	s.want(`window.navigation`, "undefined")
	s.openOther(true)
	s.wait(`window.__gofastrLiveReload.ready`)
	b.greeting = "edited again"
	s.swapTo(b)
	s.want(greetText+` + location.pathname`, "edited again/other")
	s.js(search)
	s.reloadTo(b, "the address changed")
}

func TestHotSwapRemembersThePageAcrossANavigation(t *testing.T) {
	b := firstBuild()
	b.panel = "one"
	s := newSwapSite(t, b)
	s.do("change panel", chromedp.Evaluate[chromedp.Void](`document.querySelector('#side-note').firstChild.data = 'mine'`), chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")))
	s.mark()
	b.panel = "two"
	s.reloadTo(b, "the page has changed the text the edit touches")
	s.want(texts("#side-note"), "two")
}

func TestReloadsEndWhenTwoServersTakeTurns(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	t.Setenv("GOFASTR_DEV_SWAP", "0")
	b := firstBuild()
	servers := []http.Handler{b.handler(t), b.handler(t)}
	var loads, streams atomic.Int32
	srv, ctx := newBrowserServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case dev.LiveReloadStreamURL:
			c, end := context.WithTimeout(r.Context(), 250*time.Millisecond)
			defer end()
			servers[streams.Add(1)%2].ServeHTTP(w, r.WithContext(c))
			panic(http.ErrAbortHandler)
		case "/":
			servers[loads.Add(1)%2].ServeHTTP(w, r)
		default:
			servers[0].ServeHTTP(w, r)
		}
	}))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	for deadline := time.Now().Add(30 * time.Second); streams.Load() <= 12; time.Sleep(20 * time.Millisecond) {
		req(t, !time.Now().After(deadline), "streams=%d want >12", streams.Load())
	}
	chk(t, loads.Load() >= 2 && loads.Load() <= 3, "loads=%d want 2..3", loads.Load())
}

func TestHotSwapReadsNothingWithoutAStream(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	b := firstBuild()
	b.files = map[string]string{"/extra.js": ""}
	app := b.handler(t)
	var pages, scripts atomic.Int32
	srv, ctx := newBrowserServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case dev.LiveReloadStreamURL:
			http.NotFound(w, r)
			return
		case "/", "/other":
			pages.Add(1)
		case "/extra.js":
			scripts.Add(1)
			w.Header().Set("Cache-Control", "no-store")
		}
		app.ServeHTTP(w, r)
	}))
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")),
		chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#panel")), chromedp.Sleep(600*time.Millisecond))
	chk(t, pages.Load() == 2 && scripts.Load() == 1, "pages=%d scripts=%d", pages.Load(), scripts.Load())
}

func TestHotSwapNamesAReplacedServerTimingHeader(t *testing.T) {
	t.Setenv("GOFASTR_DEV", "1")
	b := firstBuild()
	b.header = http.Header{"Server-Timing": {"db;dur=5"}}
	s := newSwapSiteRaw(t, b)
	s.wait(`window.__gofastrLiveReload?.build`)
	s.sleep(400)
	s.js(`window.__kept = true`)
	b.greeting, b.header = "edited", nil
	s.reloadTo(b, "something replaces the Server-Timing header")
	s.want(greetText, "edited")
}

func TestHotSwapReloadsWhenTheHeaderGoes(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	b.header, b.greeting = http.Header{"Server-Timing": {"db;dur=5"}}, "edited"
	s.reloadTo(b, "something replaces the Server-Timing header")
	s.want(greetText, "edited")
}

func TestHotSwapWithAServiceWorker(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.pwa = true
	s := newSwapSite(t, b)
	s.wait(`navigator.serviceWorker.controller`)
	s.do("load through worker", chromedp.Navigate(s.srv.URL+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.mark()
	gone := make(chan struct{})
	leave := sync.OnceFunc(func() { h := heldBuild("building", ""); s.cur.Store(&h); close(gone) })
	b.primary, b.greeting, b.css = "#b00020", "never shown", func(http.ResponseWriter) bool { leave(); panic(http.ErrAbortHandler) }
	s.serve(b.handler(t))
	waitCh(t, gone, "the page never asked for the new app.css")
	s.sleep(500)
	s.want(`window.__kept + `+greetText, "truehello")
	b.css, b.primary, b.greeting = nil, "#b00021", "shown"
	s.swapTo(b)
	s.want(greetText, "shown")
}

func TestHotSwapPastAnAssetItCannotRead(t *testing.T) {
	t.Parallel()
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = fmt.Fprint(w, `<svg xmlns="http://www.w3.org/2000/svg"/>`)
	}))
	defer store.Close()
	pic := func(h http.HandlerFunc) func(*router.Router) {
		return func(rt *router.Router) { rt.Get("/pic.svg", h) }
	}
	away := func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, store.URL+"/x.svg", http.StatusFound)
	}
	drops := func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }
	for name, tc := range map[string]struct {
		first, next func(*router.Router)
		reason      string
	}{
		"a redirect to a file store": {pic(away), pic(away), ""},
		"one that never answers":     {pic(drops), pic(drops), ""},
		"one that answered before":   {drawing("a"), pic(drops), "/pic.svg could not be read"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), tc.first
			s := newSwapSite(t, b)
			s.wait(`performance.getEntriesByName(location.origin + '/pic.svg').length`)
			b.greeting, b.mount = "edited", tc.next
			if tc.reason != "" {
				s.reloadTo(b, tc.reason)
				return
			}
			s.swapTo(b)
			s.want(greetText, "edited")
		})
	}
}

func TestHotSwapWaitsWhenTheAppGoesWhileItReadsAFile(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw, b.mount = fixed(`<img alt="" src="/pic.svg">`), drawing("a")
	s := newSwapSite(t, b)
	gone := make(chan struct{})
	leave := sync.OnceFunc(func() { h := heldBuild("building", ""); s.cur.Store(&h); close(gone) })
	s.js(`console.error = (...a) => { window.__wrong = a.join(' '); }; undefined`)
	next := b
	next.greeting = "never shown"
	next.mount = func(rt *router.Router) {
		rt.Get("/pic.svg", http.HandlerFunc(func(http.ResponseWriter, *http.Request) { leave(); panic(http.ErrAbortHandler) }))
	}
	s.serve(next.handler(t))
	waitCh(t, gone, "the page never asked for the image")
	s.sleep(500)
	s.want(`window.__kept + `+greetText+` + (window.__wrong || '')`, "truehello")
	b.greeting = "shown"
	s.swapTo(b)
	s.want(greetText, "shown")
}

func TestHotSwapWithAPasswordInTheAddress(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	s.do("open with password", chromedp.Navigate(strings.Replace(s.srv.URL, "://", "://ann:secret@", 1)+"/"), chromedp.WaitReady(chromedp.CSS("#greeting")))
	s.mark()
	b.greeting = "edited"
	s.swapTo(b)
	s.want(greetText, "edited")
}

func TestHotSwapReloadsWhenOnlyOneRequestFails(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	b.greeting = "edited"
	h := b.handler(t)
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" && r.Header.Get("Sec-Fetch-Dest") == "empty" {
			panic(http.ErrAbortHandler)
		}
		h.ServeHTTP(w, r)
	}))
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.want(`window.__gofastrLiveReload.reason + '/' + `+greetText, "/ could not be read/edited")
}

func TestLiveReloadSaysItIsWaiting(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	const waiting = `window.__gofastrLiveReload.waiting`
	s.wait(waiting + ` === false`)
	s.serve(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	s.wait(waiting)
	s.serve(heldBuild("building", ""))
	s.sleep(700)
	s.want(waiting, "true")
	b.greeting = "edited"
	h := b.handler(t)
	s.js(`(() => { const look = setInterval(() => { if (window.__gofastrLiveReload.waiting) return; clearInterval(look); window.__shown = document.querySelector('#greeting').textContent; }, 1); })()`)
	s.serve(h)
	s.wait(`window.__shown`)
	s.want(`window.__shown`, "edited")
	s.serve(h)
	s.sleep(700)
	s.want(waiting, "false")
	s.serve(heldBuild("build-failed", "boom"))
	s.wait(`document.querySelector('fui-dev-failure')`)
	s.wait(waiting + ` === false`)
}

func TestLiveReloadWaitsForTheSecondOfTwoSaves(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	b.greeting, b.primary = "second", "#b00020"
	asked := make(chan struct{}, 9)
	b.css = func(http.ResponseWriter) bool { asked <- struct{}{}; time.Sleep(time.Second); return false }
	h := b.handler(t)
	var streams atomic.Int32
	drop := make(chan struct{})
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path != dev.LiveReloadStreamURL:
			h.ServeHTTP(w, r)
		case streams.Add(1) == 1:
			ctx, cancel := context.WithCancel(r.Context())
			go func() { <-drop; cancel() }()
			h.ServeHTTP(w, r.WithContext(ctx))
		default:
			w.Header().Set("Content-Type", "text/event-stream")
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}))
	<-asked
	close(drop)
	s.wait(greetText + ` === 'second'`)
	s.sleep(500)
	s.want(`window.__gofastrLiveReload.waiting`, "true")
}

func TestLiveReloadWaitsWhenTheAppGoesDuringASwap(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	h, held := b.handler(t), heldBuild("building", "")
	var gone atomic.Bool
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gone.Load() && r.URL.Path != dev.LiveReloadStreamURL {
			held.ServeHTTP(w, r)
			return
		}
		gone.CompareAndSwap(false, r.URL.Path == "/")
		h.ServeHTTP(w, r)
	}))
	s.wait(`performance.getEntriesByName(location.origin + '/__livereload.js').length > 1`)
	s.sleep(300)
	s.want(`window.__gofastrLiveReload.waiting + '/' + window.__kept`, "true/true")
}

func TestLiveReloadWaitsForNoStreamItWasRefused(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	h := b.handler(t)
	var asked atomic.Int32
	s.serve(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == dev.LiveReloadStreamURL {
			http.NotFound(w, r)
			if r.Referer() != s.srv.URL+"/" {
				asked.Add(1)
			}
			return
		}
		h.ServeHTTP(w, r)
	}))
	s.do("open", chromedp.Navigate(s.srv.URL+"/other"), chromedp.WaitReady(chromedp.CSS("#panel")))
	for deadline := time.Now().Add(5 * time.Second); asked.Load() == 0 && time.Now().Before(deadline); {
		time.Sleep(20 * time.Millisecond)
	}
	s.sleep(300)
	s.want(`window.__gofastrLiveReload.waiting`, "false")
}

func TestHotSwapReloadsUnderAnOverlay(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.over = true
	s := newSwapSite(t, b)
	s.do("open over", chromedp.Click(chromedp.CSS("#to-other")), chromedp.WaitVisible(chromedp.CSS("#cui-intercept #panel")))
	s.wait(`window.__gofastrLiveReload.ready`)
	b.greeting = "edited"
	s.reloadTo(b, "a page is open over another one")
	s.want(greetText+` + location.pathname`, "edited/other")
}

func TestHotSwapStopsWhenThePageMovesOn(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	s := newSwapSite(t, b)
	asked, release := make(chan struct{}), make(chan struct{})
	answer := sync.OnceFunc(func() { close(release) })
	defer answer()
	b.primary, b.greeting = "#b00020", "edited"
	b.css = func(http.ResponseWriter) bool {
		select {
		case <-asked:
		default:
			close(asked)
			<-release
		}
		return false
	}
	s.serve(b.handler(t))
	waitCh(t, asked, "the page never asked for the new app.css")
	s.openOther(true)
	answer()
	s.wait(`document.readyState === 'complete' && !window.__kept`)
	s.want(`window.__gofastrLiveReload.reason + location.pathname`, "the page moved on while the swap was loading/other")
}

type followed struct {
	asks  atomic.Int32
	opens func(int32) bool
}

func (f *followed) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if !f.opens(f.asks.Add(1)) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = fmt.Fprint(w, "event: ready\ndata: 1\n\n")
}

func TestFollowSlowsDownAndGivesUp(t *testing.T) {
	t.Parallel()
	req(t, strings.Count(devmode.FollowJS, "? 2000 :") == 1, "follow.js wait changed")
	never := func(int32) bool { return false }
	later := &followed{opens: func(a int32) bool { return a == 1 }}
	insist, refused := &followed{opens: never}, &followed{opens: never}
	ends := &followed{opens: func(int32) bool { return true }}
	back := &followed{opens: func(a int32) bool { return a == 1 || a == 17 }}
	mux := http.NewServeMux()
	for p, h := range map[string]http.Handler{"/later": later, "/insist": insist, "/never": refused, "/ends": ends, "/back": back} {
		mux.Handle(p, h)
	}
	mux.HandleFunc("/dead", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<!doctype html><script src="/follow.js"></script>`)
	})
	mux.HandleFunc("/follow.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = fmt.Fprint(w, strings.Replace(devmode.FollowJS, "? 2000 :", "? 10 :", 1)+`window.refusals = window.drops = window.nevers = 0; follow('/later', () => {}, { refused: () => window.refusals++ }); follow('/insist', () => {}, { insist: true }); follow('/dead', () => {}, { down: () => window.drops++ }); follow('/ends', () => {}); follow('/never', () => {}, { refused: () => window.nevers++ }); follow('/back', () => {});`)
	})
	srv, ctx := newBrowserServer(t, mux)
	chromedptest.MustDo(t, ctx, chromedp.Navigate(srv.URL+"/"), chromedp.Sleep(6*time.Second))
	var refusals, drops, nevers int
	chromedptest.MustDo(t, ctx, chromedptest.EvalInto(`window.refusals`, &refusals), chromedptest.EvalInto(`window.drops`, &drops), chromedptest.EvalInto(`window.nevers`, &nevers))
	for _, c := range []struct {
		what        string
		got, lo, hi int
	}{
		{"later", int(later.asks.Load()), 21, 21},
		{"refusals", refusals, 20, 20},
		{"insist", int(insist.asks.Load()), 30, 1 << 30},
		{"drops", drops, 15, 30},
		{"ends", int(ends.asks.Load()), drops + 5, 1 << 30},
		{"refused", int(refused.asks.Load()), 1, 1},
		{"nevers", nevers, 0, 0},
		{"back", int(back.asks.Load()), 37, 37},
	} {
		chk(t, c.got >= c.lo && c.got <= c.hi, "%s=%d want %d..%d", c.what, c.got, c.lo, c.hi)
	}
}

func TestFollowWaits(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.Handle("/refused", &followed{opens: func(a int32) bool { return a == 1 }})
	mux.HandleFunc("/dead", func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) })
	mux.HandleFunc("/{$}", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprint(w, `<!doctype html><script src="/follow.js"></script>`)
	})
	mux.HandleFunc("/follow.js", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/javascript")
		_, _ = fmt.Fprint(w, devmode.FollowJS+`const later = setTimeout, waits = window.waits = { '/dead': [], '/refused': [] }, said = window.said = []; console.warn = (...a) => said.push(a.join(' ')); let on = ''; window.setTimeout = (f, ms) => { const at = on; waits[at].push(ms); return later(() => { on = at; f(); }, 0); }; const Stream = EventSource; window.EventSource = class extends Stream { constructor(url) { super(url); this.addEventListener('error', () => { on = url; }); } }; follow('/dead', () => {}); follow('/refused', () => {});`)
	})
	srv, ctx := newBrowserServer(t, mux)
	s := &swapSite{t: t, srv: srv, ctx: ctx}
	s.do("open", chromedp.Navigate(srv.URL+"/"))
	s.wait(`waits['/dead'].length > 100 && said.length`)
	s.want(`[0, 19, 20, 40, 79, 99].map((i) => waits['/dead'][i]).join()`, "150,150,525,1025,2000,2000")
	s.want(`waits['/refused'].join()`, "150"+strings.Repeat(",2000", 19))
	s.want(`said.join()`, "[gofastr] the server refused /refused 20 times in a row, so this tab no longer follows it. Reload the page.")
}

func (s *swapSite) clickFailPart(part string) {
	s.t.Helper()
	var x, y float64
	_, _ = fmt.Sscan(s.eval(`(() => { const r = document.querySelector('fui-dev-failure').shadowRoot.querySelector('`+part+`').getBoundingClientRect(); return [r.left + r.width / 2, r.top + r.height / 2].join(' '); })()`), &x, &y)
	s.do("press "+part, chromedp.MouseClickXY(x, y))
}

func TestFailurePanelByKeyboard(t *testing.T) {
	t.Parallel()
	const at = `(document.activeElement.shadowRoot?.activeElement || document.activeElement).localName + '/' + document.activeElement.id`
	s := newSwapSite(t, firstBuild())
	s.do("open", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")))
	s.wait(`document.activeElement.id === 'quick-in' && window.__gofastr.loadedModules.overlay`)
	s.serve(heldBuild("build-failed", strings.Repeat("boom.go:3:1: undefined: x\n", 80)))
	s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
	s.do("tab", chromedp.KeyEvent("\t"))
	s.want(at, "button/")
	s.do("tab", chromedp.KeyEvent("\t"))
	s.want(at, "pre/")
	s.do("tab", chromedp.KeyEvent("\t"))
	s.want(`document.querySelector('#quick-in').closest('dialog').contains(document.activeElement) && document.activeElement.localName !== 'fui-dev-failure'`, "true")
	s.do("focus", chromedp.Focus(chromedp.CSS("#quick-in")), chromedp.KeyEvent("\t"), chromedp.KeyEvent("\x1b"))
	s.want(`document.querySelector('fui-dev-failure')`, "null")
	s.want(at, "input/quick-in")
	s.want(`document.querySelector('#quick-in').closest('dialog').matches(':modal')`, "true")
	s.do("esc", chromedp.KeyEvent("\x1b"))
	s.wait(`!document.querySelector('#quick-in')`)
}

func TestFailurePanelWhileItIsRead(t *testing.T) {
	t.Parallel()
	s := newSwapSite(t, firstBuild())
	fail := func(out string) {
		s.serve(heldBuild("build-failed", out))
		s.wait(`document.querySelector('fui-dev-failure')?.shadowRoot.querySelector('pre')?.textContent === '` + out + `'`)
	}
	fail("boom.go:3:1")
	s.js(`document.querySelector('fui-dev-failure').shadowRoot.querySelector('pre').focus()`)
	fail("boom.go:4:1")
	s.want(`document.activeElement.shadowRoot?.activeElement.localName`, "pre")
	s.want(`(() => { const p = document.querySelector('fui-dev-failure'), said = p.shadowRoot.querySelector('[role=alert]').textContent; return said !== '' && said === p.getAttribute('aria-label'); })()`, "true")
}

func TestFailurePanelOverAPopover(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw = fixed(`<button id="pop" popovertarget="box">Pop</button><div id="box" popover><input id="in-box"></div><dialog id="native"><p>native</p></dialog><details id="more"><summary>More</summary>x</details>`)
	s := newSwapSite(t, b)
	s.do("open and type", chromedp.Click(chromedp.CSS("#pop")), chromedp.WaitVisible(chromedp.CSS("#in-box")), chromedp.SendKeys(chromedp.CSS("#in-box"), "kept"))
	s.serve(heldBuild("build-failed", "boom.go:3:1"))
	s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
	const open = `document.querySelector('#box').matches(':popover-open') + '/' + document.querySelector('#in-box').value + '/' + document.activeElement.id`
	s.clickFailPart("p")
	s.want(open, "true/kept/in-box")
	s.js(`document.addEventListener('click', () => { window.__outside = true; })`)
	s.clickFailPart("button")
	s.want(`document.querySelector('fui-dev-failure')`, "null")
	s.want(`window.__outside`, "undefined")
	s.want(open, "true/kept/in-box")
}

func TestFailurePanelInsideTheLastOneOpened(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ markup, open, top string }{
		"dialogs":            {`<dialog id="a"><p>a</p></dialog><dialog id="b"><p>b</p></dialog>`, `document.querySelector('#b').showModal(); document.querySelector('#a').showModal()`, "a"},
		"again":              {`<dialog id="a"><p>a</p></dialog><dialog id="b"><p>b</p></dialog>`, `const [a, b] = document.querySelectorAll('dialog'); a.showModal(); b.showModal(); a.close(); a.showModal()`, "a"},
		"closed":             {`<dialog id="a"><p>a</p></dialog><dialog id="b"><p>b</p></dialog>`, `const [a, b] = document.querySelectorAll('dialog'); a.showModal(); b.showModal(); b.close()`, "a"},
		"before this script": {`<dialog id="a"><p>a</p></dialog><script>document.querySelector('#a').showModal()</script>`, ``, "a"},
		"a manual popover":   {`<dialog id="a"><p>a</p><div id="t" popover="manual">t</div></dialog>`, `document.querySelector('#a').showModal(); document.querySelector('#t').showPopover()`, "a"},
		"a popover behind":   {`<dialog id="a"><p>a</p></dialog><div id="t" popover>t</div>`, `document.querySelector('#a').showModal(); document.querySelector('#t').showPopover()`, "a"},
		"popovers":           {`<div id="a" popover>a</div><div id="b" popover><button popovertarget="a">a</button></div>`, `document.querySelector('#b').showPopover(); document.querySelector('#b button').click()`, "a"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.raw = fixed(tc.markup)
			s := newSwapSite(t, b)
			s.js(`(() => { ` + tc.open + `; })()`)
			s.serve(heldBuild("build-failed", "boom.go:3:1"))
			s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
			s.want(`document.querySelector('fui-dev-failure').parentNode.id`, tc.top)
			s.clickFailPart("button")
			s.want(`document.querySelector('fui-dev-failure')`, "null")
			s.want(`document.querySelector('#`+tc.top+`').matches(':modal, :popover-open')`, "true")
		})
	}
}

func TestFailurePanelOutlivesItsDialog(t *testing.T) {
	t.Parallel()
	b := firstBuild()
	b.raw = fixed(`<div id="box"><dialog id="d"><p>d</p></dialog></div>`)
	s := newSwapSite(t, b)
	s.js(`document.querySelector('#d').showModal()`)
	s.serve(heldBuild("build-failed", "boom.go:3:1"))
	s.wait(`document.querySelector('fui-dev-failure')?.parentNode.id === 'd'`)
	s.js(`document.querySelector('#box').replaceChildren()`)
	s.wait(`document.querySelector('fui-dev-failure')?.matches(':popover-open')`)
}

func runFailureStaysOnTop(t *testing.T, old bool) {
	const onTop = `(() => { const el = document.querySelector('fui-dev-failure'), r = el?.getBoundingClientRect(); return el?.matches(':popover-open') && document.elementFromPoint(r.left + r.width / 2, r.top + 8) === el; })()`
	b := firstBuild()
	b.raw = fixed(`<div id="box" popover="manual"><p>box</p></div><dialog id="native"><p>native</p></dialog>`)
	s := newSwapSite(t, b)
	run := func(js string) { s.js(js + `; undefined`); s.sleep(150); s.wait(onTop) }
	if old {
		s.js(`window.addEventListener('toggle', (e) => { if (e.target.localName === 'dialog') e.stopImmediatePropagation(); }, true)`)
	}
	s.do("open modal once", chromedp.Click(chromedp.CSS("#open")), chromedp.WaitVisible(chromedp.CSS("#quick-in")), chromedp.Evaluate[chromedp.Void](`window.__gofastr.closeWidget('quick')`))
	s.wait(`!document.querySelector('#quick-in')`)
	s.js(`document.querySelector('#box').style.cssText = document.querySelector('#native').style.cssText = 'position: fixed; inset: 0; width: 100vw; height: 100vh; max-width: none; max-height: none; box-sizing: border-box'; undefined`)
	s.serve(heldBuild("build-failed", "boom.go:3:1"))
	s.wait(onTop)
	run(`document.querySelector('#box').showPopover()`)
	run(`document.querySelector('#box').hidePopover()`)
	if !old {
		run(`document.querySelector('#native').showModal()`)
	} else {
		s.js(`document.querySelector('#native').showModal()`)
		s.serve(heldBuild("build-failed", "boom.go:3:2"))
		s.wait(onTop)
	}
	run(`document.querySelector('#native').close()`)
	run(`document.querySelector('#open').click()`)
	s.wait(`document.querySelector('#quick-in')`)
	s.wait(`document.querySelector('fui-dev-failure').closest('dialog')`)
	run(`window.__gofastr.closeWidget('quick')`)
	s.want(`!document.querySelector('fui-dev-failure').closest('dialog')`, "true")
}

func TestFailurePanelStaysOnTop(t *testing.T) {
	t.Parallel()
	for _, old := range []bool{false, true} {
		t.Run(fmt.Sprintf("without dialog toggle events %v", old), func(t *testing.T) { runFailureStaysOnTop(t, old) })
	}
}
