package dev_test

import (
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/chromedp/chromedp"
)

// A field that took over another's name is that other one.
func TestHotSwapKeepsTextUnderItsName(t *testing.T) {
	t.Parallel()
	const values = `[...document.querySelectorAll('#zone input')].map((x) => x.name + '=' + x.value).join()`
	form := replacer(`<form>%</form>`)
	phone := replacer(`<input name="%" placeholder="Phone">`)
	runTypedCases(t, []typedCase{
		{name: "the first of two fields that went", first: form(`<input name="first"><input name="last">`), script: fill("#zone input", 0, "Ann"), next: form(`<input name="last">`), show: values, want: "last=", warned: saysDropped + "first"},
		{name: "a field in front that took the name", first: form(`<p><input name="work"></p>`), script: fill("#zone input", 0, "a@work"), next: form(`<p><input name="home"><input name="work"></p>`), show: values, want: "home=,work=a@work"},
		{name: "a field that took the name of the next", first: form(phone("home") + phone("work")), script: fill("#zone input", 0, "555"), next: form(phone("work") + phone("cell")), show: values, want: "work=,cell=", reload: "home" + newField},
		{name: "a field whose name one before it took", first: form(phone("home")), script: fill("#zone input", 0, "555"), next: form(phone("cell") + phone("home")), show: values, want: "cell=,home=555"},
		{name: "a field whose name one in a new box took", first: form(`<p>` + phone("home") + `</p>`), script: fill("#zone input", 0, "555"), next: form(`<p>` + phone("cell") + `</p><div>` + phone("home") + `</div>`), show: values, want: "cell=,home=", reload: "home" + newField},
		{name: "two fields that swapped names", first: form(phone("home") + phone("work")), script: fill("#zone input", 0, "555"), next: form(phone("work") + phone("home")), show: values, want: "work=,home=", reload: "home" + newField},
		{name: "another name in place", first: form(phone("home")), script: fill("#zone input", 0, "555"), next: form(phone("private")), show: values, want: "private=555"},
	})
}

// What a field is for may stand in its own name, or in the fields beside it.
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
		{name: "a number in its name", first: form(`<textarea name="reply[12]" placeholder="Reply"></textarea>`), script: hello, next: form(`<textarea name="reply[13]" placeholder="Reply"></textarea>`), want: "reply%5B13%5D=", reload: "reply[12]" + newAbout},
		{name: "a number in its id", first: form(`<textarea id="reply-12" name="reply" placeholder="Reply"></textarea>`), script: hello, next: form(`<textarea id="reply-13" name="reply" placeholder="Reply"></textarea>`), want: "reply=", reload: "reply" + newAbout},
		{name: "another choice from the server", first: form(who("ann") + body), script: hello, next: form(who("bob") + body), want: "to=bob&body=", reload: "body" + newTarget},
		{name: "another choice of several from the server", first: form(`<select name="to" multiple><option selected>ann</option><option>bob</option><option selected>cid</option></select>` + body), script: hello,
			next: form(`<select name="to" multiple><option>ann</option><option selected>bob</option><option selected>cid</option></select>` + body), want: "to=bob&to=cid&body=", reload: "body" + newTarget},
		{name: "another subject from the server", first: form(`<input name="re" value="ann">` + body), script: hello, next: form(`<input name="re" value="bob">` + body), want: "re=bob&body=", reload: "body" + newTarget},
		{name: "another box ticked by the server", first: form(`<input type="checkbox" name="all">` + body), script: hello, next: form(`<input type="checkbox" name="all" checked>` + body), want: "all=on&body=", reload: "body" + newTarget},
		{name: "one more choice", first: form(who("ann") + body), script: hello, next: form(strings.Replace(who("ann"), "</select>", "<option>cid</option></select>", 1) + body), want: "to=ann&body=hello"},
		{name: "one more field, and one that went", first: form(`<input name="re" value="ann">` + body), script: hello, next: form(`<input name="cc" value="bob">` + body), want: "cc=bob&body=hello"},
		{name: "a row before it for another record", first: rows("ann", "bob"), script: fill("textarea", 1, "for bob"), next: rows("dee", "bob"), want: "who=dee&body=&who=bob&body=for+bob"},
	})

	const editor = `<div id="ed" contenteditable></div>`
	write := `document.querySelector('#ed').innerHTML = '<b>hello</b>';`
	add := `document.querySelector('#f').insertAdjacentHTML('beforeend', '<input name="tag" value="red">');`
	const text = `document.querySelector('#ed').textContent`
	runSwapCases(t, []swapCase{
		{name: "formatted text under another number", first: zoned(`<h2>Ticket 12</h2>` + editor), script: write, next: zoned(`<h2>Ticket 13</h2>` + editor),
			reload: "the page has changed what is inside div#ed, and the page around it is about something else now", want: map[string]string{text: ""}},
		{name: "formatted text beside another word", first: zoned(`<h2>Ticket 12</h2>` + editor), script: write, next: zoned(`<h2>Ticket 12, late</h2>` + editor), want: map[string]string{text: "hello"}},
		{name: "a field that a script added", first: zoned(`<form id="f" action="/t/7"></form>`), script: add, next: zoned(`<form id="f" action="/t/8"></form>`),
			reload: "the page has changed what is inside form#f, and the edit changes what it sends, or where", want: map[string]string{sent: ""}},
	})
}

// Every render may draw anew an attribute of what a field stands in.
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
			s.do("type", chromedp.Evaluate[chromedp.Void](fill("#zone input", 0, "typed")+"undefined"))
			b.raw = page("two")
			s.swapTo(b)
			s.want(`document.querySelector('#zone input').value + document.querySelector('#zone p').textContent`, "typedtwo")
		})
	}
}

// What a script changed, in a region that polls or beside what it took out.
func TestHotSwapReloadsForWhatAScriptPutThere(t *testing.T) {
	t.Parallel()
	poll := replacer(`<div id="part" data-cui-poll="60s" data-cui-poll-src="/feed">%</div>`)
	pane := replacer(`<h3>ann</h3><form><input type="hidden" name="id" value="ann"><textarea name="reply"></textarea>%</form>`)
	const bob = `document.querySelector('#part h3').textContent = 'bob'; document.querySelector('[name=id]').value = 'bob';`
	link := replacer(`<p>%<a href="/u/ann">ann</a><i>zoe</i></p>`)
	const out = `document.querySelector('#zone p a').remove();`
	runSwapCases(t, []swapCase{
		{name: "another record with a reply in a polled region", first: zoned(poll(pane(""))), script: bob + fill("textarea", 0, "for bob"), next: zoned(poll(pane("<b>new</b>"))), reload: "the page has changed ", want: map[string]string{sent: "id=ann&reply="}},
		{name: "another record in a polled region", first: zoned(poll(`<h3>ann</h3>`)), script: `document.querySelector('#part h3').textContent = 'bob';`, next: zoned(poll(`<h3>ann</h3><b>new</b>`)), want: map[string]string{texts("#part"): "annnew"}},
		{name: "text before what a script took out", first: zoned(link("")), script: out, next: zoned(link("Overdue: ")), reload: "the page has changed p", want: map[string]string{texts("#zone p"): "Overdue: annzoe"}},
		{name: "a line break before what a script took out", first: zoned(link("")), script: out, next: zoned(link("\n")), want: map[string]string{`document.querySelector('#zone p').textContent.trim()`: "zoe"}},
	})

	t.Run("the save after one that a region showed already", func(t *testing.T) {
		devEnv(t)
		page := func(more string) func() string {
			return fixed(`<div id="who" data-cui-poll="60s" data-cui-poll-src="/who"><h2>ann</h2></div><div id="acts" data-cui-poll="60s" data-cui-poll-src="/acts"><button>Follow</button>` + more + `</div>`)
		}
		b := firstBuild()
		b.raw = page("")
		s := newSwapSite(t, b)
		s.do("poll", chromedp.Evaluate[chromedp.Void](`document.querySelector('#who h2').textContent = 'yan'; document.querySelector('#acts').innerHTML = '<button>Follow</button><b>new</b>';`))
		b.raw = page("<b>new</b>")
		s.swapTo(b)
		b.raw = page("<b>new</b>" + deleteAnn)
		s.reloadTo(b, "the page has changed div#who")
		s.want(`document.querySelector('#who').textContent + document.querySelector('#acts a').getAttribute('href')`, "ann/delete/ann")
	})
}

// An app may keep an id that it counts out in an attribute of its own.
func TestHotSwapFollowsACountedIDInAnAttributeOfTheApp(t *testing.T) {
	t.Parallel()
	devEnv(t)
	for name, attr := range map[string]string{"an id": `data-dialog="%s"`, "a selector": `data-target="#%s"`} {
		t.Run(name, func(t *testing.T) {
			// The first process has counted one id out before the page.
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
