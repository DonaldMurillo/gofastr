package board_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/chromedp"
)

func step(node, key string) chromedp.Action[chromedp.Void] {
	return do(fmt.Sprintf("el('%s', '%s').focus(); type('keydown', '%s'); type('keyup', '%[3]s')", node, grip, key))
}

// rpc.js drops the request of a board when another control sets its signal all
// the same. The change goes again, unless the server already had it.
func TestADroppedChangeGoesAgain(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	asked := func(when, want string) {
		t.Helper()
		if got := h.log(); got != want {
			t.Errorf("%s the server was asked for %s, want %s", when, got, want)
		}
	}
	chromedptest.MustDo(t, tab, do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`))
	if got := ask(t, tab, `[at('b'), el('b').dataset.fuiBoardAt]`); got != "400 60,400 40" {
		t.Errorf("while the move goes again the node is at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[2]()`), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle))
	asked("after a dropped move", "other, b to 400 60")

	// The server has the change, and only its answer is lost.
	chromedptest.MustDo(t, tab, do(`hold(true)`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('b').dataset.fuiBoardAt === '400 80' && `+idle), poll(frames))
	chromedptest.MustDo(t, tab, do(`el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click()`), poll(`gates.length === 3`), do(`fire('#other')`), poll(`gates.length === 4`))
	if got := ask(t, tab, `said()`); strings.Contains(got, "joined") {
		t.Errorf("before the answer the board says %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[3]()`), poll(`said().includes('Third')`), poll(frames))
	asked("after two lost answers", "other, b to 400 60, b to 400 80, other, b out stuck in, other")
	if got := ask(t, tab, `[gates.length, el('b', '[data-fui-board-out]').ariaPressed]`); got != "4,false" {
		t.Errorf("after the lost answers: %s", got)
	}
}

// A move whose request another one dropped after the reader left its page is not
// sent again, nor is what waited behind it: sent now it could undo what the other
// one did. The reader hears of it, unless the server had said that it took it.
func TestAChangeOvertakenOnTheNextPage(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	open := func(id string) chromedp.Action[chromedp.Void] {
		return poll(`view()?.ariaLabel === 'Record ` + id + `' && !!el('a').style.left`)
	}
	// This page has no place for toasts, so they are in the plain one of the runtime.
	const toasts = `[...document.querySelectorAll('#cui-toast-fallback strong')].map((el) => el.textContent)`
	leave := func(id string) []chromedp.Action[chromedp.Void] {
		return []chromedp.Action[chromedp.Void]{do(`window.__gofastr.navigate('/record?id=` + id + `')`), open(id)}
	}
	check := func(when, asked, said string) {
		t.Helper()
		chromedptest.MustDo(t, tab, poll(idle), poll(`(`+toasts+`).length > 0 || new Promise((r) => setTimeout(() => r(true), 500))`))
		// The toast can be there before the server has the other request.
		for i := 0; i < 200 && h.log() != asked; i++ {
			time.Sleep(20 * time.Millisecond)
		}
		if got := h.log(); got != asked {
			t.Errorf("%s the server was asked for %s, want %s", when, got, asked)
		}
		if got := ask(t, tab, toasts); got != said {
			t.Errorf("%s the page says %q, want %q", when, got, said)
		}
	}
	chromedptest.MustDo(t, tab, leave("1")...)
	chromedptest.MustDo(t, tab, do(`hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`))
	chromedptest.MustDo(t, tab, leave("2")...)
	chromedptest.MustDo(t, tab, do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`))
	check("after a control of the next page", "other", `Some changes to "Record 1" may not be saved.`)

	// The request that came between was one of the page before.
	chromedptest.MustDo(t, tab, do(`document.querySelector('#cui-toast-fallback').replaceChildren(); hold()`), step("a", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`))
	chromedptest.MustDo(t, tab, leave("1")...)
	chromedptest.MustDo(t, tab, do(`gates[1]()`))
	check("after a control of the page before", "other, other", `Some changes to "Three steps" may not be saved.`)

	// Its answer came before the reader left, and the next change waited for it.
	chromedptest.MustDo(t, tab, do(`document.querySelector('#cui-toast-fallback').replaceChildren(); hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`))
	chromedptest.MustDo(t, tab, leave("2")...)
	chromedptest.MustDo(t, tab, do(`gates[2]()`), poll(`gates.length === 4`), do(`gates[3]()`))
	check("after an answer on its own page", "other, other, other, a to 40 60, b to 400 60", "")

	// The server had said yes, and only its board is still on the way.
	chromedptest.MustDo(t, tab, do(`hold()`), step("stuck", "ArrowDown"), poll(`gates.length === 1`), do(`gates[0](new Response(new ReadableStream({ start: (body) => { window.body = body; } }), { headers: { 'Content-Type': 'text/html' } }))`), poll(frames))
	chromedptest.MustDo(t, tab, leave("1")...)
	chromedptest.MustDo(t, tab, do(`fire('#other')`), poll(`gates.length === 2`), do(`body.error(new DOMException('', 'AbortError')); gates[1]()`))
	check("after a change that the server took", "other, other, other, a to 40 60, b to 400 60, other", "")

	// A move that waits for a control of its page is overtaken too, but only by a
	// request for its own signal.
	chromedptest.MustDo(t, tab, do(`hold(); fire('#other')`), poll(`gates.length === 1`), step("a", "ArrowDown"), poll(frames))
	chromedptest.MustDo(t, tab, leave("2")...)
	chromedptest.MustDo(t, tab, do(`document.querySelector('#more').setAttribute('data-cui-rpc-signal', 'else'); fire('#more')`), poll(`gates.length === 2`), do(`gates[1](); gates[0]()`), poll(`gates.length === 3`), do(`gates[2]()`))
	check("after a control of another signal", "other, other, other, a to 40 60, b to 400 60, other, other, other, a to 40 80", "")
	chromedptest.MustDo(t, tab, do(`hold(); fire('#other')`), poll(`gates.length === 1`), step("a", "ArrowDown"), poll(frames))
	chromedptest.MustDo(t, tab, leave("1")...)
	chromedptest.MustDo(t, tab, do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`))
	check("after a move that waited", "other, other, other, a to 40 60, b to 400 60, other, other, other, a to 40 80, other", `Some changes to "Record 2" may not be saved.`)

	// So is one that waits for a control that then asks once more.
	chromedptest.MustDo(t, tab, poll(`view()?.ariaLabel === 'Three steps' && !!el('a').style.left`), do(`document.querySelector('#cui-toast-fallback').replaceChildren(); hold(); fire('#other')`), poll(`gates.length === 1`), step("a", "ArrowDown"), poll(frames), do(`fire('#other')`), poll(`gates.length === 2`))
	chromedptest.MustDo(t, tab, leave("2")...)
	chromedptest.MustDo(t, tab, do(`gates[1]()`))
	check("after a control that asked twice", "other, other, other, a to 40 60, b to 400 60, other, other, other, a to 40 80, other, other", `Some changes to "Three steps" may not be saved.`)
}

// What a board sends in its turn overtakes nothing: another board that waited
// meanwhile still sends its change, also when an answer has taken it away.
func TestABoardOvertakesNothing(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`swap((html) => html + html.replaceAll('id="board', 'id="late'))`), poll(`!!document.querySelector('#late [data-fui-board-node]')?.style.left`),
		do(`hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`),
		do(`document.querySelector('#late [data-fui-board-node="stuck"] `+grip+`').focus(); type('keydown', 'ArrowDown'); type('keyup', 'ArrowDown')`), poll(frames))
	for i := range 3 {
		chromedptest.MustDo(t, tab, poll(fmt.Sprintf(`gates.length === %d`, i+1)), do(fmt.Sprintf(`gates[%d]()`, i)))
	}
	chromedptest.MustDo(t, tab, poll(`answers === 3`))
	if got := h.log(); got != "a to 40 60, b to 400 60, stuck to 400 260" {
		t.Errorf("the server was asked for %s", got)
	}
}

// A change goes once more only when its own request was dropped, and what waited
// behind it goes after it.
func TestAChangeGoesNoMoreThanItMust(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	// The server refuses it the second time.
	chromedptest.MustDo(t, tab, do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2](refusal())`), poll(idle), poll(frames))
	if got := ask(t, tab, `[gates.length, at('b'), document.querySelector('#other').inert]`); got != "3,400 40,false" {
		t.Errorf("after a refusal: %s", got)
	}
	// Something else on the page is busy.
	const busy = `for (const signal of ['lamp', '']) { const lamp = document.createElement('i'); lamp.className = 'cui-loading'; if (signal) lamp.setAttribute('data-cui-rpc-signal', signal); document.body.append(lamp); lamp.setAttribute('aria-busy', 'true'); setTimeout(() => lamp.remove()); }`
	chromedptest.MustDo(t, tab, do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(busy), poll(frames), do(`gates[0](refusal())`), poll(idle), poll(frames))
	if got := ask(t, tab, `[gates.length, at('b')]`); got != "1,400 40" {
		t.Errorf("after a refusal while something else is busy: %s", got)
	}
	// The server has the first change, and the second waits.
	chromedptest.MustDo(t, tab, do(`hold(true)`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click(); fire('#other')`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`gates.length === 3`), do(`gates[2]()`), poll(`said().includes('Third') && `+idle))
	if got := h.log(); got != "other, b to 400 60, other, b out stuck in" {
		t.Errorf("the server was asked for %s", got)
	}
	// Move does not say what its answer is for.
	chromedptest.MustDo(t, tab, do(`hold(); swap((html) => html.replaceAll(' data-cui-rpc-signal="board"', ''))`), poll(frames), step("b", "ArrowDown"), step("a", "ArrowDown"), poll(`gates.length > 0`), do(busy), poll(frames))
	if got := ask(t, tab, `gates.length`); got != "1" {
		t.Errorf("%s changes go at a time", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(idle), poll(frames))
	if got := ask(t, tab, `[gates.length, at('b'), at('a')]`); got != "2,400 60,40 60" {
		t.Errorf("without a signal: %s", got)
	}
}

// A control that an update brings while a request is out waits too, and one
// around the button that sent it does not.
func TestNewControlsWait(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`),
		do(`swap((html) => html.replace('Some text', '<button data-cui-rpc="/other" data-cui-rpc-signal="board" name="new">New</button>'))`), poll(frames))
	if got := ask(t, tab, `[el('b', '[name=new]').inert, at('b')]`); got != "true,400 60" {
		t.Errorf("while a move is out a new button is inert, and the node is at: %s", got)
	}
	// One that gets the focus back does not wait.
	chromedptest.MustDo(t, tab, do(`document.querySelector('#region').append(Object.assign(document.createElement('button'), { id: 'beside' })); document.querySelector('#beside').setAttribute('data-cui-rpc-signal', 'board'); document.querySelector('#beside').focus()`),
		do(`swap((html) => html + '<button id="beside" data-cui-rpc="/other" data-cui-rpc-signal="board">Beside</button>')`), poll(frames))
	if got := ask(t, tab, `[document.activeElement.id, document.querySelector('#beside').inert, document.querySelector('#other').inert]`); got != "beside,false,true" {
		t.Errorf("a new button in the place of the one with the focus: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle),
		do(`document.activeElement.blur(); const other = document.querySelector('#other'), box = document.createElement('div'); box.setAttribute('data-cui-rpc-signal', 'board'); other.before(box); box.append(document.createElement('select'), other); fire('#other')`), poll(`gates.length === 2`))
	if got := ask(t, tab, `[box.inert, box.firstChild.inert, other.inert]`); got != "false,true,false" {
		t.Errorf("around the button that asks: %s", got)
	}
}

// The fields of a form that is on its way can be used: it goes again with what
// they hold then. So can the board, whose changes wait.
func TestWhatCanBeUsedMeanwhile(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	// One form in node a, three in node b, and three and a button beside the
	// board. The first of b has a second field and a button.
	chromedptest.MustDo(t, tab, do(`const ask = ' data-cui-rpc-signal="board" data-cui-rpc=', form = (to, more = '') => '<form' + ask + to + '><input name="one">' + more + '</form>';
		window.put = () => swap((html) => html.replace(/<button(?=[^>]*id="inside")/, form('/other') + '<button')
			.replace('Some text', form('/other', '<input name="two"><button type="button"' + ask + '/other>Remove</button>') + form('/text') + form('/other')) + form('/other') + form('/other') + form('/text') + '<button id="alone"' + ask + '/other>Alone</button>');
		window.go = (form) => window.__gofastr.dispatchRPC(form); put()`), poll(frames))
	state := func(when, want string) {
		t.Helper()
		if got := ask(t, tab, `[...document.querySelectorAll('#region form, #alone')].map((el) => Number(el.inert)).join('') + ' ' + [...el('b', 'form').elements].map((el) => Number(!!el.closest('[inert]'))).join('') + ' ' + (document.activeElement.name || '')`); got != want {
			t.Errorf("%s, these forms and the button, and these parts of the second form, are inert, and the focus is on: %s, want %s", when, got, want)
		}
	}
	chromedptest.MustDo(t, tab, do(`hold(); el('b', '[name=one]').focus(); go(el('b', 'form'))`), poll(`gates.length === 1`))
	state("while the second form is out", "10111111 001 one")
	chromedptest.MustDo(t, tab, do(`put(); el('b', 'form').before(Object.assign(document.createElement('button'), { id: 'first' })); document.querySelector('#first').setAttribute('data-cui-rpc', '/text')`), poll(frames))
	state("after an update that brings a button", "10111111 001 one")
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`!document.querySelector('#other').inert`), do(`put()`), poll(frames), do(`document.activeElement.blur(); hold(); go(document.querySelectorAll('#region form')[4])`), poll(`gates.length === 1`))
	state("while a form beside the board is out", "11110111 111 ")
	// Beside the board nothing tells two of one address apart.
	chromedptest.MustDo(t, tab, do(`put()`), poll(frames))
	state("after another update", "11110011 111 ")
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`!document.querySelector('#other').inert`), do(`put()`), poll(frames), do(`hold(); go(document.querySelector('#alone'))`), poll(`gates.length === 1`), do(`put()`), poll(frames))
	state("when an update took the button that asked away", "11111111 111 ")
	chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`!document.querySelector('#other').inert`), do(`hold(); const region = document.querySelector('#region'), box = document.createElement('div'); region.before(box); box.append(region); box.setAttribute('data-cui-rpc-signal', 'board'); fire('#other')`), poll(`gates.length === 1`))
	const own = `['#region', '#inside', '#board-zoom-in'].map((id) => document.querySelector(id).closest('[inert]')?.id), !!el('a', '` + grip + `').closest('[inert]'), !!el('a', '[data-fui-board-out]').closest('[inert]')`
	if got := ask(t, tab, `[`+own+`]`); got != ",inside,,false,false" {
		t.Errorf("in a form around the board what waits is %s", got)
	}
}

// A request can be out before the code that sends changes is there.
func TestARequestBeforeTheBoard(t *testing.T) {
	t.Parallel()
	h, base := startHost(t)
	tab := openPage(t, base+"/shown")
	chromedptest.MustDo(t, tab, do(`hold(); document.querySelector('#other').click()`), poll(`gates.length === 1`), do(`if (window.__gofastr.loadedModules['canvas-board-send']) throw new Error('too soon'); window.asks = document.createElement('i'); asks.setAttribute('data-cui-rpc-signal', 'board'); asks.setAttribute('aria-busy', 'true'); document.body.append(asks.cloneNode(), asks); asks.className = 'cui-loading'; window.__gofastr.navigate('/')`),
		poll(`view()?.ariaLabel === 'Three steps' && !!window.__gofastr.loadedModules['canvas-board-edit']`), step("b", "ArrowDown"), poll(frames))
	if got := ask(t, tab, `[at('b'), !!document.querySelector('[data-fui-board-send]')]`); got != "400 60,false" {
		t.Errorf("while a request is out: %s", got)
	}
	// An app can say that a control is busy, and no request ends that. One was there
	// before the code, and two are new.
	chromedptest.MustDo(t, tab, do(`const form = document.createElement('form'); form.setAttribute('data-cui-rpc', '/other'); form.setAttribute('data-cui-rpc-signal', 'board'); document.body.append(form); for (const el of [form, document.querySelector('#more')]) el.setAttribute('aria-busy', 'true'); asks.removeAttribute('aria-busy'); window.__gofastr.fetch = real`), poll(`el('b').dataset.fuiBoardAt === '400 60'`))
	if got := h.log(); !strings.HasSuffix(got, "b to 400 60") {
		t.Errorf("the server was asked for %s", got)
	}
}

// A move waits for rpc.js to load, and the kernel drops it when the reader goes
// to another page meanwhile.
func TestAMoveThatWaitsForItsCode(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/record?id=1')`), poll(`view()?.ariaLabel === 'Record 1' && !!el('a').style.left`),
		do(`window.dispatch = window.__gofastr.dispatchRPC; window.__gofastr.dispatchRPC = () => {}`), step("a", "ArrowDown"), poll(frames),
		do(`window.__gofastr.dispatchRPC = dispatch; window.__gofastr.navigate('/record?id=2')`), poll(`view()?.ariaLabel === 'Record 2' && !!el('a').style.left`), step("a", "ArrowRight"), poll(`el('a').dataset.fuiBoardAt === '60 40'`))
	if got := h.log(); got != "1 a to 40 60, 2 a to 60 40" {
		t.Errorf("the server was asked for %s", got)
	}
}

// Two boards can come in one answer.
func TestTwoBoardsInOneRegion(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`window.both = () => swap((html) => { html = html.replace('Some text', '<input name="note">'); return html + html.replaceAll('id="board', 'id="late'); }); both()`), poll(`!!document.querySelector('#late [data-fui-board-node]')?.style.left`),
		do(`window.late = (s) => document.querySelector('#late [data-fui-board-node="b"] ' + s); document.querySelector('#late-zoom-in').click(); late('[name]').value = 'typed'; late('[name]').focus()`))
	const seen = `[window.__gofastr._board.boardOf(document.querySelector('#late')).zoom, late('[name]').value, document.activeElement === late('[name]'), document.querySelector('#late').classList.contains('is-joining'), said()]`
	chromedptest.MustDo(t, tab, do(`late('[data-fui-board-out]').click(); late('[name]').focus()`))
	before := ask(t, tab, seen)
	chromedptest.MustDo(t, tab, do(`both()`), poll(frames), do(`both()`), poll(frames))
	if got := ask(t, tab, seen); got != before || !strings.HasPrefix(got, "1.25,typed,true,true,") || !strings.Contains(got, "Choose what Second goes to") {
		t.Errorf("after an update the second board has %s, want %s", got, before)
	}
}

// In a dialog the page around it is silent, so the board speaks inside it.
func TestTheBoardSpeaksInADialog(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	const line = `[...document.querySelectorAll('p[role=status].fui-visually-hidden')].map((e) => e.closest('dialog, #region, main, body').id || e.parentNode.tagName)`
	if got := ask(t, tab, line); got != "BODY" {
		t.Errorf("on the page the board speaks in %s", got)
	}
	chromedptest.MustDo(t, tab, do(`const box = document.createElement('dialog'); box.id = 'box'; document.body.append(box); box.append(document.querySelector('#region')); box.showModal()`), step("b", "ArrowDown"))
	if got := ask(t, tab, `[`+line+`, said()]`); got != "box,Second is 400 across and 60 down." {
		t.Errorf("in a dialog the board speaks in and says %s", got)
	}
	chromedptest.MustDo(t, tab, poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle), do(`document.activeElement.blur()`),
		do(`box.close(); document.body.append(document.querySelector('#region')); document.querySelector('#region').dataset.cuiWidget = ''; swap()`))
	if got := ask(t, tab, line); got != "region" {
		t.Errorf("in a widget the board speaks in %s", got)
	}
}

func showsRecord(id string) chromedp.Action[chromedp.Void] {
	return poll(`view()?.ariaLabel === 'Opened ` + id + `' && !!el('a').style.left`)
}

func click(id string) chromedp.Action[chromedp.Void] {
	return do(`document.querySelector('#` + id + `').click()`)
}

// openPane opens record 1 in a pane over the page /none.
func openPane(t *testing.T) (*host, context.Context) {
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/none')`), poll(`location.pathname === '/none' && !!document.querySelector('#to-1')`), click("to-1"), showsRecord("1"))
	return h, tab
}

// What a board in a pane still has to send goes to its own record, also when the
// pane closed or shows another one, whose board has the same ID. An answer writes
// the address of the pane that the board is in, and no other.
func TestABoardInAPane(t *testing.T) {
	t.Parallel()
	closed := []chromedp.Action[chromedp.Void]{do(`history.back()`), poll(`!document.querySelector('#cui-intercept') && location.pathname === '/none'`)}
	for name, tc := range map[string]struct {
		leave []chromedp.Action[chromedp.Void]
		id    string
		where string
	}{
		"closed":       {closed, "", "/none,false,0"},
		"another pane": {append(closed, click("to-2"), showsRecord("2")), "2", "/pane?id=2,true,0"},
		"the next":     {[]chromedp.Action[chromedp.Void]{click("next"), showsRecord("2")}, "2", "/pane?id=2,true,0"},
		"itself":       {[]chromedp.Action[chromedp.Void]{do(`window.was = view()`), click("again"), poll(`view() !== was`), showsRecord("1")}, "1", "/pane?again&id=1,true,0"},
	} {
		t.Run(name, func(t *testing.T) { leavePane(t, tc.leave, tc.id, tc.where) })
	}
}

func leavePane(t *testing.T, leave []chromedp.Action[chromedp.Void], id, to string) {
	const where = `[location.pathname + location.search, !!document.querySelector('#cui-intercept'), document.querySelectorAll('[data-fui-board-send]').length]`
	h, tab := openPane(t)
	chromedptest.MustDo(t, tab, do(`hold()`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`))
	chromedptest.MustDo(t, tab, leave...)
	chromedptest.MustDo(t, tab, poll(frames), do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1](); window.__gofastr.fetch = real`), poll(`answers === 2`), poll(idle), poll(frames))
	if got := ask(t, tab, where); got != to || h.log() != "1 a to 40 60, 1 b to 400 60" {
		t.Errorf("then: %s, and the server was asked to put %s", got, h.log())
	}
	if id == "" {
		chromedptest.MustDo(t, tab, click("to-1"), showsRecord("1"))
		if got := ask(t, tab, `[at('a'), at('b')]`); got != "40 60,400 60" {
			t.Errorf("in the pane opened again the nodes are at %s", got)
		}
		return
	}
	// It shows the two moves with the next answer.
	chromedptest.MustDo(t, tab, step("a", "ArrowDown"), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle))
	if got := ask(t, tab, where); got != "/pane?moved&id="+id+",true,1" || !strings.HasSuffix(h.log(), ", "+id+" a to 40 60") {
		t.Errorf("after a move: %s, and the server was asked to put %s", got, h.log())
	}
	if got := ask(t, tab, `[!!document.querySelector('#cui-intercept p[role=status].fui-visually-hidden'), said()]`); got != "true,First is 40 across and 60 down." {
		t.Errorf("in the pane, and what the board says: %s", got)
	}
}

// The answer to a button of the pane can come when the pane shows another record.
// With an ID for each record, a move that waited for it goes to its own. With a
// signal for each, the move does not wait, and the pane keeps its record.
func TestALateAnswerInAPane(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ own, wait, shows, then string }{
		"an ID":    {"own", "400 60,1", "1", "2 b to 400 60"},
		"a signal": {"signal", "400 60,2", "2", "2 b to 400 60, 2 a to 40 60"},
	} {
		t.Run(name, func(t *testing.T) {
			h, tab := openBoard(t)
			open := func(link, id string) chromedp.Action[chromedp.Void] {
				return do(`{ const to = document.querySelector('#` + link + `'); to.setAttribute('href', to.getAttribute('href') + '&` + tc.own + `=-` + id + `'); to.click(); }`)
			}
			chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/none')`), poll(`location.pathname === '/none' && !!document.querySelector('#to-1')`), open("to-1", "1"), showsRecord("1"),
				do(`hold()`), click("undo"), poll(`gates.length === 1`), open("next", "2"), showsRecord("2"), step("b", "ArrowDown"), poll(frames))
			if got := ask(t, tab, `[at('b'), gates.length]`); got != tc.wait {
				t.Errorf("where the node is, and how many requests are out: %s, want %s", got, tc.wait)
			}
			chromedptest.MustDo(t, tab, do(`gates[0]()`), poll(`gates.length === 2`), showsRecord(tc.shows), do(`gates[1](); window.__gofastr.fetch = real`), poll(`answers === 2`), poll(idle), poll(frames))
			if tc.shows == "2" {
				chromedptest.MustDo(t, tab, step("a", "ArrowDown"), poll(`el('a').dataset.fuiBoardAt === '40 60' && `+idle), showsRecord("2"))
			}
			if got := h.log(); got != tc.then {
				t.Errorf("the server was asked to put %s, want %s", got, tc.then)
			}
		})
	}
}

// Escape ends a wire or a drag and leaves the pane open. One that went with its
// board, when the pane was loaded again, is not there to end, so Escape closes the
// pane.
func TestEscapeInAPane(t *testing.T) {
	t.Parallel()
	for _, what := range []string{"wire", "drag"} {
		t.Run(what, func(t *testing.T) {
			_, tab := openPane(t)
			chromedptest.MustDo(t, tab, click("next"), showsRecord("2"))
			from := middleOf(t, tab, `el('b', '`+grip+`')`)
			begin := []chromedp.Action[chromedp.Void]{do(`el('b', '[data-fui-board-out]').click()`)}
			if what == "drag" {
				begin = []chromedp.Action[chromedp.Void]{press(from), drag(from.by(20, 20)), drag(from.by(50, 50))}
			}
			escape := func(want string) {
				t.Helper()
				chromedptest.MustDo(t, tab, do(`window.began = !!was.querySelector('.is-joining, .is-held'); type('keydown', 'Escape')`))
				if got := ask(t, tab, `[began, !!was.querySelector('.is-joining, .is-held'), !!document.querySelector('#cui-intercept')]`); got != want {
					t.Errorf("there was a %s, there is one after Escape, and the pane is there: %s, want %s", what, got, want)
				}
			}
			chromedptest.MustDo(t, tab, append(begin, do(`window.was = document.querySelector('#opened')`))...)
			escape("true,false,true")
			chromedptest.MustDo(t, tab, drop(from.by(50, 50)))
			chromedptest.MustDo(t, tab, append(begin, do(`history.back()`), poll(`!was.isConnected`), showsRecord("1"))...)
			escape("true,false,false")
		})
	}
}

// So does what a board in a widget still has to send when that opens for another
// record.
func TestABoardInAnotherWidget(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`hold(); document.querySelector('#region').replaceChildren(); window.put = (id) => {
			const box = document.createElement('div'), html = first.replaceAll('"/move"', '"/move?id=' + id + '"');
			box.dataset.cuiWidget = 'record';
			box.innerHTML = window.__gofastr._html?.(html) ?? html;
			document.body.append(box);
			return box;
		}; window.box = put(1)`), poll(`!!el('a')?.style.left`), step("a", "ArrowDown"), step("b", "ArrowDown"), poll(`gates.length === 1`),
		do(`box.remove(); put(2)`), poll(`!!el('a')?.style.left`), poll(frames), do(`gates[0]()`), poll(`gates.length === 2`), do(`gates[1]()`), poll(`answers === 2`))
	if got := h.log(); got != "1 a to 40 60, 1 b to 400 60" {
		t.Errorf("the server was asked to put %s", got)
	}
}

// A wire is joined when the server took it.
func TestARefusedWireIsNotJoined(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`window.__gofastr.fetch = async () => refusal(); el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click()`),
		poll(`!!document.querySelector('[data-fui-board-send]')`), poll(idle), poll(frames))
	if got := ask(t, tab, `said()`); strings.Contains(got, "Third") {
		t.Errorf("after a refusal the board says %s", got)
	}
	// A refusal brings no new board, and the other controls can be used all the same.
	if got := ask(t, tab, `[...document.querySelectorAll('#other, #more')].map((el) => el.inert)`); got != "false,false" {
		t.Errorf("after a refusal the other controls are inert: %s", got)
	}
}

// An answer that breaks off brings no board, whatever its status says: the
// change counts as refused, and the next goes.
func TestAnAnswerThatBreaksOff(t *testing.T) {
	t.Parallel()
	h, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`hold(); window.cut = () => new Response(new ReadableStream({ start: (it) => { it.enqueue(new Uint8Array(9)); it.error(new Error('cut')); } }), { headers: { 'Content-Type': 'text/html' } })`),
		do(`el('b', '[data-fui-board-out]').click(); el('stuck', '[data-fui-board-in]').click()`), step("b", "ArrowDown"), step("a", "ArrowDown"), poll(`gates.length === 1`), do(`gates[0](cut())`), poll(`gates.length === 2`), poll(frames))
	if got := ask(t, tab, `[said().includes('Third'), at('b')]`); got != "false,400 60" {
		t.Errorf("after a cut answer to a wire the board says it is joined, and the next change shows: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[1](cut())`), poll(`gates.length === 3`), poll(frames))
	if got := ask(t, tab, `[at('b'), at('a')]`); got != "400 40,40 60" {
		t.Errorf("after a cut answer to a move the nodes are at %s", got)
	}
	chromedptest.MustDo(t, tab, do(`gates[2]()`), poll(`el('a').dataset.fuiBoardAt === '40 60' && `+idle), poll(frames), step("b", "ArrowDown"), poll(`gates.length === 4`), do(`gates[3]()`), poll(`el('b').dataset.fuiBoardAt === '400 60' && `+idle))
	if got := h.log(); got != "a to 40 60, b to 400 60" {
		t.Errorf("the server was asked for %s", got)
	}
	// The runtime says nothing of an answer that comes in on another page. What it
	// said of an earlier change of a board that stays is not of this one.
	_, tab = openBoard(t)
	chromedptest.MustDo(t, tab, do(late+`swap((html) => html.replaceAll('id="board', 'id="kept')); document.body.append(document.querySelector('#region'))`), poll(`!!el('b')?.style.left`), poll(frames),
		do(`hold()`), step("b", "ArrowDown"), poll(`gates.length === 1`), do(`gates[0](refusal())`), poll(`at('b') === '400 40'`), step("b", "ArrowDown"), poll(`gates.length === 2`), do(`window.answer = late(''); gates[1](answer)`), poll(pause),
		do(`window.__gofastr.navigate('/none')`), poll(`document.querySelector('main').textContent.includes('No board')`), do(`answer.end()`), poll(idle), poll(frames))
	if got := ask(t, tab, `at('b')`); got != "400 60" {
		t.Errorf("after a move that the server took, and a refused one before it, the node is at %s", got)
	}
}

// Nothing stays of the boards of pages the reader left but where they looked.
func TestAPageThatWasLeftIsLetGo(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`window.left = []`))
	for _, id := range []string{"1", "2", "3"} {
		chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/record?id=`+id+`')`), poll(`view()?.ariaLabel === 'Record `+id+`' && !!el('a').style.left`), step("a", "ArrowDown"), poll(`document.querySelectorAll('[data-fui-board-send]').length === 1 && `+idle), do(`left.push(new WeakRef(document.querySelector('canvas')))`))
	}
	const place = `zoom() + ' ' + Math.round(mid(el('a')).x)`
	before := ask(t, tab, `(document.querySelector('#board-zoom-in').click(), `+place+`)`)
	chromedptest.MustDo(t, tab, do(`window.__gofastr.navigate('/none')`), poll(`!view()`), poll(frames))
	if got := ask(t, tab, `[document.querySelectorAll('[data-fui-board-send]').length, document.querySelectorAll('p[role=status].fui-visually-hidden').length]`); got != "0,0" {
		t.Errorf("the page has the forms and lines of the boards before: %s", got)
	}
	for i := 0; i < 20 && ask(t, tab, `left.some((ref) => ref.deref())`) == "true"; i++ {
		chromedptest.MustDo(t, tab, poll(`new Promise((r) => setTimeout(() => r(true), 100))`), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
	}
	if got := ask(t, tab, `left.map((ref) => !!ref.deref())`); got != "false,false,false" {
		t.Errorf("the page still holds the boards before: %s", got)
	}
	chromedptest.MustDo(t, tab, chromedp.NavigateBack(), poll(`view()?.ariaLabel === 'Record 3' && !!el('a').style.left`))
	if got := ask(t, tab, place); got != before {
		t.Errorf("the last board comes back at %s, want %s", got, before)
	}
}

// An answer that comes before the browser told of a scroll by keys leaves the
// board where they took it.
func TestAnUpdateRightAfterAKey(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click(); view().scrollTo(0, 0)`), poll(frames),
		do(`el('stuck', '`+grip+`').focus({ preventScroll: true }); type('keydown', 'ArrowDown', { shiftKey: true }); window.was = sizes(); swap()`), poll(frames))
	if got := ask(t, tab, `[sizes() === was, was !== '0 0', sizes(), was]`); !strings.HasPrefix(got, "true,true") {
		t.Errorf("the update took the board away from where the key put it: %s", got)
	}
}

// A board that is off the page when its answer comes is as it was when it is back.
func TestAnAnswerToABoardThatIsAway(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	const place = `zoom() + ' ' + sizes()`
	chromedptest.MustDo(t, tab, do(`for (let i = 0; i < 3; i++) document.querySelector('#board-zoom-in').click(); hold()`), step("a", "ArrowDown"), poll(`gates.length === 1`), poll(frames))
	before := ask(t, tab, place)
	chromedptest.MustDo(t, tab, do(`const real = window.fetch; window.fetch = async () => { window.fetch = real; return refusal(); }; document.querySelector('#region').replaceChildren(); gates[0]()`), poll(idle), poll(frames), do(`swap()`), poll(frames))
	if got := ask(t, tab, `[at('a'), `+place+`]`); got != "40 40,"+before {
		t.Errorf("the board comes back at %s, want %s", got, before)
	}
}

// A click on a board that came a moment ago does nothing, and breaks nothing.
func TestAClickBeforeTheBoardIsReady(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`swap(); el('b').click(); el('b', '[data-fui-board-out]').click()`), poll(frames))
	if got := ask(t, tab, `document.querySelector('#board').classList.contains('is-joining')`); got != "false" {
		t.Error("the click started a wire")
	}
}

// The button beside the board that the reader pressed is replaced too, and has
// the focus again when it has an id.
func TestAControlBesideTheBoardKeepsTheFocus(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	// One of two buttons for one list has it.
	chromedptest.MustDo(t, tab, do(`window.two = [1, 2].map(() => { const el = document.createElement('button'); el.setAttribute('aria-controls', 'both'); document.body.append(el); return el; }); two[1].focus(); swap()`), poll(frames))
	if got := ask(t, tab, `two.indexOf(document.activeElement)`); got != "1" {
		t.Errorf("an update moves the focus to %s", got)
	}
	chromedptest.MustDo(t, tab, do(`window.beside = () => swap((html) => '<button id="run">Run</button><button>Stop</button><button aria-controls="list">Menu</button>' + html); beside()`), poll(`!!el('b')?.style.left`), do(`document.querySelector('#run').focus()`), do(`beside()`), poll(frames))
	if got := ask(t, tab, `document.activeElement.id`); got != "run" {
		t.Errorf("after an update the focus is on %q", got)
	}
	chromedptest.MustDo(t, tab, do(`document.querySelector('[aria-controls=list]').focus(); beside()`), poll(frames))
	if got := ask(t, tab, `document.activeElement.textContent`); got != "Menu" {
		t.Errorf("after an update the focus is on %q, want the menu", got)
	}
	chromedptest.MustDo(t, tab, do(`document.querySelector('#run + button').focus(); beside()`), poll(frames))
	if got := ask(t, tab, `document.activeElement.tagName`); got != "BODY" {
		t.Errorf("a button without an id gave the focus to %s", got)
	}
}
