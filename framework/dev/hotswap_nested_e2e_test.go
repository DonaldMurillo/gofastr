package dev_test

import (
	"cmp"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework/ui"
)

// A field may stand in several parts, such as a line of a product. Its text
// stays when each of them is about the same record in the new build.
func TestHotSwapKeepsTextInPartsWithinParts(t *testing.T) {
	t.Parallel()
	const inCards = `[...document.querySelectorAll('#zone input')].map((x) => x.closest('.card').querySelector('h2, h3').textContent + ' ' + (x.closest('.line')?.firstChild.data.trim() || x.name) + '=' + x.value).filter((s) => !s.endsWith('=')).join()`
	// Each field stands in a box of its own.
	card := replacer(`<div class="card"><h3>%</h3><div class="field"><label>Qty <input name="qty"></label></div><div class="field"><label>Note <input name="note"></label></div></div>`)
	bare := replacer(`<div class="card"><h3>%</h3><label>Qty <input name="qty"></label><label>Note <input name="note"></label></div>`)
	uiCards := func(names ...string) string {
		out := ""
		for i, n := range names {
			var fields []render.HTML
			for _, f := range []string{"qty", "note"} {
				fields = append(fields, ui.TextField(ui.TextFieldConfig{Name: f, ID: fmt.Sprintf("%s-%d", f, i), Label: strings.ToUpper(f)}))
			}
			out += `<div class="card">` + string(ui.Card(ui.CardConfig{Heading: n}, fields...)) + `</div>`
		}
		return out
	}
	product := func(card, line, more, name string, sizes ...string) string {
		lines := repeated(replacer(`<`+line+` class="line">% <label>Qty <input name="qty"></label>`+more+`</`+line+`>`), sizes...)
		if line == "li" {
			lines = `<ul>` + lines + `</ul>`
		}
		return `<` + card + ` class="card"><h3>` + name + `</h3>` + lines + `</` + card + `>`
	}
	const button = `<button type="button">Go</button>`
	section := func(tag, name string, fields ...string) string {
		return `<` + tag + ` class="card"><h3>` + name + `</h3>` + repeated(replacer(`<p><label>% <input name="%"></label></p>`), fields...) + `</` + tag + `>`
	}
	bobs := fill("#zone input", 2, "bobs")
	coats := fill("#zone input", 2, "12")
	runTypedCases(t, []typedCase{
		{name: "another record", first: repeated(card, "ann", "bob"), script: bobs, next: repeated(card, "ann", "dee"), show: inCards, warned: saysDropped + "qty"},
		{name: "one more record, and the last one gone", first: repeated(card, "ann", "bob"), script: bobs, next: repeated(card, "cid", "ann"), show: inCards, warned: saysDropped + "qty"},
		{name: "another record in a card of the library", first: uiCards("ann", "bob"), script: bobs, next: uiCards("ann", "dee"), show: inCards, warned: saysDropped + "qty"},
		{name: "one more record above", first: repeated(card, "ann", "bob"), script: bobs, next: repeated(card, "cid", "ann", "bob"), show: inCards, want: "bob qty=bobs"},
		{name: "fields without their box", first: repeated(card, "ann", "bob"), script: bobs, next: repeated(bare, "bob", "ann"), show: inCards, want: "bob qty=bobs"},
		{name: "the box of a lone field", first: `<form><div class="field"><label>Mail <input name="mail"></label></div><div class="field"><label>City <input name="city"></label></div></form>`, script: fill("#zone input", 0, "a@b.c"), next: `<form><label>Mail <input name="mail"></label><label>City <input name="city"></label></form>`, want: "mail=a%40b.c&city="},
		{name: "another product with the same sizes", first: product("li", "li", "", "Shirt", "small", "large") + product("li", "li", "", "Coat", "small", "large"), script: coats,
			next: product("li", "li", "", "Shirt", "small", "large") + product("li", "li", "", "Hat", "small", "large"), show: inCards, warned: saysDropped + "qty"},
		{name: "a size more in one product, and an edit to each line", first: product("div", "div", button, "Shirt", "small") + product("div", "div", button, "Coat", "large", "small", "wide"), script: coats,
			next: product("div", "div", "", "Shirt", "medium", "small") + product("div", "div", "", "Coat", "wide", "small", "large"), show: inCards, want: "Coat small=12"},
		{name: "a new product before one that lost a size", first: product("section", "li", "", "Coat", "small", "large", "wide"), script: fill("#zone input", 0, "12"),
			next: product("section", "li", "", "Hat", "medium", "small") + product("section", "li", "", "Coat", "large", "wide"), show: inCards, warned: saysDropped + "qty"},
		{name: "a lone row that went", first: `<ul><li><b>ann</b> <label>Qty <input name="q"></label></li></ul>`, script: fill("#zone input", 0, "anns"), next: `<div><b>bob</b> <label>Qty <input name="q"></label></div>`, show: `document.querySelector('#zone input').value`, warned: saysDropped + "q"},
		{name: "a label that was in a lone row", first: `<ul><li>Note <input name="q"></li></ul>`, script: fill("#zone input", 0, "hello"), next: `<div>Note <input name="q"></div>`, show: `document.querySelector('#zone input').value`, want: "hello"},
		{name: "one more section, and fields in another order", first: section("section", "Home", "street", "city", "zip"), script: fill("#zone input", 0, "1 Elm"),
			next: section("section", "Home", "city", "street", "zip") + section("section", "Work", "city", "street", "zip"), show: inCards, want: "Home street=1 Elm"},
		{name: "one more form, and fields in another order", first: section("form", "Home", "street", "city", "zip"), script: fill("#zone input", 0, "1 Elm"),
			next: section("form", "Home", "city", "street", "zip") + section("form", "Work", "city", "street", "zip"), show: inCards, want: "Home street=1 Elm"},
	})
}

// A table may give each record more than one row.
func TestHotSwapKeepsTextInTheRowsOfARecord(t *testing.T) {
	t.Parallel()
	const show = `(() => { let who = ''; return [...document.querySelectorAll('#zone tr')].map((r) => { who = r.querySelector('b')?.textContent || who; return [...r.querySelectorAll('input')].filter((x) => x.value).map((x) => who + '=' + x.value).join(); }).filter(Boolean).join(); })()`
	table := func(rows string) string { return `<table>` + rows + `</table>` }
	each := func(tpl string, names ...string) string {
		out := ""
		for i, n := range names {
			out += strings.NewReplacer("%", n, "@", fmt.Sprint(i)).Replace(tpl)
		}
		return table(out)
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
	columns := func(name string) string {
		return table(`<tr><th>` + name + `</th></tr><tr><td><input name="lines[0].qty"></td></tr><tr><td><input name="lines[1].qty"></td></tr><tr><td>Total <i>12</i></td></tr>`)
	}
	runTypedCases(t, []typedCase{
		{name: "names that are positions", first: each(numbers, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: each(numbers, "ann", "dee"), show: show, warned: saysDropped + "lines[1].qty"},
		{name: "names that are positions, and an edit", first: each(numbers, "ann", "bob"), script: fill("#zone input", 1, "bobs"), next: strings.ReplaceAll(each(numbers, "ann", "bob"), "<input", "<i>new</i><input"), show: show, want: "bob=bobs"},
		{name: "a name in both rows", first: each(again, "ann", "bob"), script: fill("#zone input", 0, "anns"), next: each(again, "dee", "bob"), show: show, warned: saysDropped + "qty"},
		{name: "a name in both rows, in another order", first: each(again, "ann", "bob"), script: fill("#zone input", 0, "anns"), next: each(again, "bob", "ann"), show: show, want: "ann=anns"},
		{name: "two rows that are alike", first: each(twice, "Mon", "Tue"), script: fill("#zone input", 2, "1") + fill("#zone input", 3, "2"), next: each(twice, "Mon", "Wed"), show: show, warned: saysDropped + "hours, hours"},
		{name: "two rows that are alike, a day later", first: each(twice, "Mon", "Tue"), script: fill("#zone input", 2, "1") + fill("#zone input", 3, "2"), next: each(twice, "Tue", "Wed"), show: show, want: "Tue=1,Tue=2"},
		{name: "a name that is part of another", first: each(plain, "cid", "ray", "bob ray"), script: fill("#zone input", 1, "rays"), next: each(edited, "cid", "bob", "bob ray"), show: show, warned: saysDropped + "qty"},
		{name: "a name that two records have", first: each(row, "ann", "ann", "bob"), script: fill("#zone input", 0, "anns"), next: each(row, "dee", "dee", "bob"), show: show, warned: saysDropped + "qty"},
		{name: "a name that two records keep", first: each(row, "ann", "ann", "bob"), script: fill("#zone input", 1, "anns"), next: each(row, "ann", "ann", "bob", "cid"), show: show, want: "ann=anns"},
		{name: "a row renamed to a part of its name", first: each(headed, "Lamp XL", "Chair"), script: fill("#zone input", 0, "xl"), next: each(headed, "Lamp", "Chair"), show: show, warned: saysDropped + "lines[0].qty"},
		{name: "a row whose new record names the last one", first: each(row, "ann", "cid"), script: fill("#zone input", 0, "anns"), next: each(row, "bob, reports to ann", "cid"), show: show, warned: saysDropped + "qty"},
		{name: "headings of records as rows", first: each(headings, "ann", "bob"), script: fill("#zone input", 0, "anns"), next: each(headings, "dee", "bob"), show: show, warned: saysDropped + "qty"},
		{name: "headings of records that are built unlike", first: table(open + note + late + note), script: fill("#zone input", 0, "anns"), next: table(strings.Replace(open, "ann", "dee", 1) + note + late + note), show: show, warned: saysDropped + "note"},
		{name: "a row after another that has a badge", first: table(`<tr><td><b>ann</b><input name="qty"></td></tr><tr><td><b>bob</b><i>new</i><input name="qty"></td></tr>`), script: fill("#zone input", 1, "bobs"),
			next: table(`<tr><td><b>dee</b><input name="qty"></td></tr><tr><td><b>bob</b><i>new</i><input name="qty"></td></tr><tr><td><b>cid</b><input name="qty"></td></tr>`), show: show, want: "bob=bobs"},
		{name: "another column heading", first: columns("Count"), script: fill("#zone input", 0, "5"), next: columns("Quantity"), show: `document.querySelector('#zone input').value`, want: "5"},
	})
}

// Two cards are records of one kind, however much is in each.
func TestHotSwapTellsCardsOfAnySizeApart(t *testing.T) {
	t.Parallel()
	const js = `window.__extra = 1; window.__log = []; for (const b of document.querySelectorAll('.del')) { const id = b.dataset.id; b.addEventListener('click', () => window.__log.push(id)); }`
	const show = `[...document.querySelectorAll('#zone .ticket')].map((c) => { window.__log = []; c.querySelector('.del').click(); return c.querySelector('h3').textContent + ':' + c.querySelector('textarea').value + ':' + window.__log; }).join()`
	card := func(who string, comments int, more string) string {
		return `<div class="ticket"><h3>` + who + `</h3><ul>` + strings.Repeat(`<li>a comment</li>`, comments) + `</ul><label>Reply <textarea name="reply"` + more + `></textarea></label><button type="button" class="del" data-id="` + who + `">Close</button></div>`
	}
	const rows = ` rows="4"`
	for name, tc := range map[string]struct{ next, want string }{
		"in another order": {card("bob", 0, rows) + card("ann", 12, rows), "bob:for bob:bob,ann:for ann:"},
		"another record":   {card("ann", 12, "") + card("cid", 0, ""), "ann:for ann:ann,cid::"},
	} {
		t.Run(name, func(t *testing.T) {
			b := firstBuild()
			b.js, b.raw = js, fixed(`<div id="zone">`+card("ann", 12, "")+card("bob", 0, "")+`</div>`)
			s := newSwapSite(t, b)
			s.do("type", chromedp.Evaluate[chromedp.Void](fill("#zone textarea", 0, "for ann")+fill("#zone textarea", 1, "for bob")))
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
			page := func(buttons, word string) func() string {
				return func() string {
					return fmt.Sprintf(`<div id="zone">`+buttons+`</div><!--%[1]d %[2]s-->`, renders.Add(1)*7919, word)
				}
			}
			b := firstBuild()
			b.raw = page(tc.first, "Save")
			s := newSwapSite(t, b)
			s.do("hold on to the buttons", chromedp.Evaluate[chromedp.Void](`window.__buttons = [...document.querySelectorAll('#zone button')]; undefined`))
			b.raw = page(cmp.Or(tc.next, tc.first), "Store")
			s.swapTo(b)
			s.want(`window.__buttons.map((x) => x.isConnected + x.textContent).join()`, "trueStore one,trueStore two")
		})
	}
	// Buttons side by side, with no row around them.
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
