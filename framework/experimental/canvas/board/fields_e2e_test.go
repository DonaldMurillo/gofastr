package board_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/interactive"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/experimental/canvas/board"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/ui/theme"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/heapprofiler"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
)

// fields is a board whose node a saves its text as the reader types, and whose
// node c has a picker. It takes no text that starts with "no".
type fields struct {
	mu   sync.Mutex
	text string
	b    float64
	log  []string
}

func (f *fields) did(format string, args ...any) { f.log = append(f.log, fmt.Sprintf(format, args...)) }

func (f *fields) said() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.log, ", ")
}

func (f *fields) draw() render.HTML {
	f.mu.Lock()
	defer f.mu.Unlock()
	answer := interactive.SetSignal("board")
	people := []ui.PickerOption{{Value: "1", Label: "Ada"}, {Value: "2", Label: "Ben"}}
	return board.Render(board.Config{ID: "board", Label: "Fields", Move: interactive.Post("/move").OnSuccess(answer), Nodes: []board.Node{
		{ID: "a", Label: "First", X: 40, Y: 40, Body: interactive.LiveSearch(html.Div(html.DivConfig{},
			html.Input(html.InputConfig{Type: "text", Name: "text", Value: f.text, ExtraAttrs: html.Attrs{"aria-label": "Text"}})), interactive.Post("/text").OnSuccess(answer), 300)},
		{ID: "b", Label: "Second", X: 400, Y: f.b, Body: html.Input(html.InputConfig{Type: "text", Name: "plain", ExtraAttrs: html.Attrs{"aria-label": "Plain"}})},
		{ID: "c", Label: "Third", X: 40, Y: 240, Body: html.Form(html.FormConfig{Method: "post", Action: "/person"},
			ui.Picker(ui.PickerConfig{Name: "person", Label: "Person", Value: "1", ValueLabel: "Ada", Endpoint: "/people", Options: people}))},
	}})
}

func openFields(t *testing.T) (*fields, context.Context) {
	t.Helper()
	f := &fields{b: 40}
	site := uiapp.NewApp("board-fields").WithTheme(theme.Default())
	site.RegisterScreen(uiapp.NewScreen("/", &screen{body: func(context.Context) render.HTML { return f.draw() }}), nil)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "board-fields"}))
	answer := func(change func(r *http.Request) error) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			f.mu.Lock()
			err := change(r)
			f.mu.Unlock()
			if err != nil {
				http.Error(w, err.Error(), http.StatusUnprocessableEntity)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(f.draw()))
		})
	}
	app.Router().Post("/move", answer(func(r *http.Request) error {
		m, err := board.Moved(r)
		f.b = m.Y
		f.did("%s to %v", m.Node, m.Y)
		return err
	}))
	app.Router().Post("/text", answer(func(r *http.Request) error {
		var in struct{ Text string }
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			return err
		}
		f.did("%q", in.Text)
		if strings.HasPrefix(in.Text, "no") {
			return fmt.Errorf("refused")
		}
		f.text = in.Text
		return nil
	}))
	app.Router().Get("/other", answer(func(*http.Request) error {
		f.did("other")
		return nil
	}))
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return f, openPage(t, srv.URL+"/")
}

func write(text string) chromedp.Action[chromedp.Void] {
	return chromedptest.Send(input.InsertText, input.InsertTextParams{Text: text})
}

const (
	text   = `el('a', 'input').value`
	person = `[el('c', '[role=combobox]').value, el('c', '[type=hidden]').value]`
	pause  = `new Promise((r) => setTimeout(() => r(true), 500))`
	// late makes an answer whose text comes when its end is called.
	late = `window.late = (text) => {
		let to;
		const answer = new Response(new ReadableStream({ start: (it) => { to = it; } }), { headers: { 'Content-Type': 'text/html' } });
		answer.end = () => { to.enqueue(new TextEncoder().encode(text)); to.close(); };
		return answer;
	}; `
)

// A field that saves as the reader types saves all of it, whatever answer comes
// while they do.
func TestAnUpdateWhileTyping(t *testing.T) {
	t.Parallel()
	f, tab := openFields(t)
	down := do(`el('b', '` + grip + `').focus(); type('keydown', 'ArrowDown'); type('keyup', 'ArrowDown')`)
	// Its own answer comes, and then that of a move, before the next letters are sent.
	chromedptest.MustDo(t, tab, do(`hold(); el('a', 'input').focus()`), write("hel"), poll(`gates.length === 1`), write("lo"), do(`gates[0]()`), poll(`el('a', 'input').defaultValue === 'hel'`))
	if got := ask(t, tab, `[`+text+`, document.activeElement === el('a', 'input')]`); got != "hello,true" {
		t.Errorf("after the answer to the first letters the field holds %s", got)
	}
	chromedptest.MustDo(t, tab, poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('a', 'input').defaultValue === 'hello' && `+idle))
	chromedptest.MustDo(t, tab, write("!"), down, poll(`gates.length === 3`), do(`gates[2]()`), poll(`el('b').dataset.fuiBoardAt === '400 60'`))
	if got := ask(t, tab, text); got != "hello!" {
		t.Errorf("after the answer to a move the field holds %s", got)
	}
	chromedptest.MustDo(t, tab, poll(`gates.length === 4`), do(`gates[3]()`), poll(`el('a', 'input').defaultValue === 'hello!'`))
	if got := f.said(); got != `"hel", "hello", b to 60, "hello!"` {
		t.Errorf("the server was asked for %s", got)
	}
	// The answer to another control takes the place of its own, which had taken
	// that of a third.
	chromedptest.MustDo(t, tab, do(`el('a', 'input').focus(); fire('#more')`), poll(`gates.length === 5`), write("?"), poll(`gates.length === 6`), poll(frames), do(`fire('#other')`), poll(`gates.length === 7`), do(`gates[6]()`), poll(`gates.length === 8`), do(`gates[7]()`), poll(`el('a', 'input').defaultValue === '?hello!'`))
	if got := f.said(); !strings.HasSuffix(got, `"hello!", other, "?hello!"`) {
		t.Errorf("the server was asked for %s", got)
	}
	// What the server refused stays, and is not sent again.
	chromedptest.MustDo(t, tab, do(`window.__gofastr.fetch = real; el('a', 'input').select()`), write("no"), poll(pause), down, poll(`el('b').dataset.fuiBoardAt === '400 80'`), poll(pause))
	chromedptest.MustDo(t, tab, down, poll(`el('b').dataset.fuiBoardAt === '400 100'`), poll(pause))
	if got := ask(t, tab, text); got != "no" || !strings.HasSuffix(f.said(), `"no", b to 80, b to 100`) {
		t.Errorf("after a refusal and two moves the field holds %s, and the server was asked for %s", got, f.said())
	}
}

// A picker keeps what the reader picked, and submits what it shows.
func TestAnUpdateKeepsWhatIsPicked(t *testing.T) {
	t.Parallel()
	_, tab := openFields(t)
	chromedptest.MustDo(t, tab, do(`el('c', '[role=combobox]').focus()`), chromedp.KeyEvent(kb.ArrowDown), poll(`!el('c', '[role=listbox]').hidden`),
		do(`window.heard = []; for (const its of ['input', 'change']) document.addEventListener(its, (e) => heard.push(its + ' ' + e.target.name)); [...el('c').querySelectorAll('[role=option]')].find((one) => one.textContent.includes('Ben')).click(); heard.length = 0; window.first = document.querySelector('#region').innerHTML`),
		do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowDown'); type('keyup', 'ArrowDown')`), poll(`el('b').dataset.fuiBoardAt === '400 60'`))
	if got := ask(t, tab, `[`+person+`, heard]`); got != "Ben,2,input person,change person" {
		t.Errorf("after an update the picker shows, submits and says %s", got)
	}
	// The list stays closed, and a reader who only passes by changes nothing.
	chromedptest.MustDo(t, tab, do(`el('c', '[role=combobox]').focus()`), do(`document.activeElement.blur()`), do(`el('b', '`+grip+`').focus(); type('keydown', 'ArrowDown'); type('keyup', 'ArrowDown')`), poll(`el('b').dataset.fuiBoardAt === '400 80'`), poll(frames))
	if got := ask(t, tab, person); got != "Ben,2" {
		t.Errorf("after a second one the picker shows and submits %s", got)
	}
}

// swapped is what a node held first, what the reader did, and what came then.
type swapped struct{ what, from, does, to, want string }

func (s swapped) check(t *testing.T, tab context.Context) {
	t.Helper()
	const held = `[...el('b').querySelectorAll('[name]')].map((e) => e.type === 'checkbox' || e.type === 'radio' ? e.value + e.checked : e.value).join() + ' ' + (document.activeElement.id || document.activeElement.name || document.activeElement.tagName)`
	put := func(fields string) chromedp.Action[chromedp.Void] {
		return do(`swap((html) => html.replace('Some text', '` + fields + `'))`)
	}
	chromedptest.MustDo(t, tab, do(`document.activeElement.blur(); window.one = (s) => el('b', s)`), do(`swap()`), poll(frames), put(s.from), poll(frames), do(s.does), put(s.to), poll(frames))
	if got := ask(t, tab, held); got != s.want {
		t.Errorf("when %s the fields hold %s, want %s", s.what, got, s.want)
	}
	// An error on the way would leave the new board without its wheel.
	const wheel = `(() => { const was = zoom(); for (const deltaY of [50, -50]) { view().dispatchEvent(new WheelEvent('wheel', { deltaY, ctrlKey: true, bubbles: true, cancelable: true })); if (zoom() !== was) return true; } })()`
	if got := ask(t, tab, wheel); got != "true" {
		t.Errorf("when %s the board does not zoom", s.what)
	}
}

// Fields are told apart by their id, and then by their place among the ones of
// their name. When one of those came or went nobody knows which is which.
func TestAnUpdateFindsTheField(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	for _, s := range []swapped{
		{"a row above goes", `<input name="n" id="n1" value="1"><input name="n" id="n2" value="1">`, `one('#n2').value = '25'; one('#n2').focus()`, `<input name="n" id="n2" value="1">`, "25 n2"},
		{"a row above comes", `<input name="n" id="n1" value="1">`, `one('#n1').value = '25'; one('#n1').focus()`, `<input name="n" id="n0" value="1"><input name="n" id="n1" value="1">`, "1,25 n1"},
		{"a row without an id goes", `<input name="n" value="1"><input name="n" value="1">`, `one('[name]:last-of-type').value = '25'; one('[name]:last-of-type').focus()`, `<input name="n" value="1">`, "1 DIV"},
		{"a row without an id comes", `<input name="n" value="1">`, `one('[name]').value = '25'; one('[name]').focus()`, `<input name="n" value="1"><input name="n" value="1">`, "1,1 DIV"},
		{"a field takes a file now", `<input name="t">`, `one('input').value = '2'`, `<input type="file" name="t">`, " BODY"},
		{"two rows stay", `<input name="n" value="1"><input name="n" value="1">`, `one('[name]:last-of-type').value = '25'`, `<input name="n" value="1"><input name="n" value="1">`, "1,25 BODY"},
		{"a field turns into a list", `<input name="t">`, `one('input').value = '2'`, `<select name="t"><option>1<option>2</select>`, "1 BODY"},
		{"a script fills in a hidden field", `<input type="hidden" name="h" value="1">`, `one('input').value = '2'`, `<input type="hidden" name="h" value="1">`, "2 BODY"},
		{"the server sent no value for a slider", `<input type="range" name="k">`, `window.heard = 0; document.addEventListener('input', () => heard++)`, `<input type="range" name="k">`, "50 BODY"},
	} {
		s.check(t, tab)
	}
	if got := ask(t, tab, `heard`); got != "0" {
		t.Errorf("a field nobody touched says it changed %s times", got)
	}
	// A chosen file stays chosen.
	chromedptest.MustDo(t, tab, do(`window.put = () => swap((html) => html.replace('Some text', '<input type="file" name="f">')); put()`),
		do(`const files = new DataTransfer(); files.items.add(new File(['x'], 'one.txt')); one('input').files = files.files; put()`), poll(frames))
	if got := ask(t, tab, `one('input').files[0]?.name`); got != "one.txt" {
		t.Errorf("after an update the file field holds %s", got)
	}
}

// Of a box the value counts too, and of radio buttons which one is on.
func TestAnUpdateFindsTheChoice(t *testing.T) {
	t.Parallel()
	_, tab := openBoard(t)
	for _, s := range []swapped{
		{"the server chooses another button", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b"><input type="radio" name="r" value="c">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a"><input type="radio" name="r" value="b"><input type="radio" name="r" value="c" checked>`, "afalse,bfalse,ctrue BODY"},
		{"the server chose the first button", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, "afalse,btrue BODY"},
		{"the server chooses none", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, "afalse,bfalse BODY"},
		{"the chosen button goes", `<input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b">`, `one('[value=b]').click()`, `<input type="radio" name="r" value="a" checked>`, "atrue BODY"},
		{"a form and the node have the buttons", `<form><input type="radio" name="r" value="a" checked></form><input type="radio" name="r" value="b"><input type="radio" name="r" value="c">`, `one('[value=c]').click()`, `<form><input type="radio" name="r" value="a" checked></form><input type="radio" name="r" value="b"><input type="radio" name="r" value="c">`, "atrue,bfalse,ctrue BODY"},
		{"a node has buttons of two names", `<input type="radio" name="r" value="a" checked><input type="radio" name="s" value="b" checked><input type="radio" name="s" value="c">`, `one('[value=c]').click()`, `<input type="radio" name="r" value="a" checked><input type="radio" name="s" value="b" checked><input type="radio" name="s" value="c">`, "atrue,bfalse,ctrue BODY"},
		{"two forms have the buttons", `<form><input type="radio" name="r" value="a" checked><input type="radio" name="r" value="b"></form><form><input type="radio" name="r" value="c" checked><input type="radio" name="r" value="d"></form>`, `one('[value=d]').click()`, `<form><input type="radio" name="r" value="a"><input type="radio" name="r" value="b" checked></form><form><input type="radio" name="r" value="c" checked><input type="radio" name="r" value="d"></form>`, "afalse,btrue,cfalse,dtrue BODY"},
		{"the server checks a box", `<input type="checkbox" name="c" value="1">`, ``, `<input type="checkbox" name="c" value="1" checked>`, "1true BODY"},
		{"an option comes first", `<input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, `one('[value=b]').click(); one('[value=b]').focus()`, `<input type="radio" name="r" value="z"><input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, "zfalse,afalse,btrue r"},
		{"a box beside its hidden field", `<input type="hidden" name="on" value="0"><input type="checkbox" name="on" value="1">`, `one('[type=checkbox]').click()`, `<input type="checkbox" name="on" value="1"><input type="hidden" name="on" value="0">`, "1true,0 BODY"},
		{"the server chooses another", `<select name="s"><option>1<option>2<option>3</select>`, `one('select').value = '2'`, `<select name="s"><option>1<option>2<option selected>3</select>`, "3 BODY"},
		{"the server has other choices", `<select name="s"><option>1<option>2</select>`, `one('select').value = '2'`, `<select name="s"><option>0<option>1<option>2</select>`, "0 BODY"},
		{"the server has one more choice", `<select name="s"><option>1<option>2</select>`, `one('select').value = '2'`, `<select name="s"><option>1<option>2<option>3</select>`, "2 BODY"},
		{"the choices change places", `<select name="s"><option selected>1<option>2</select>`, `one('select').value = '2'`, `<select name="s"><option>2<option selected>1</select>`, "2 BODY"},
		{"several choices change places", `<select multiple name="s"><option selected>1<option selected>2<option>3</select>`, `for (const it of one('select').options) it.selected = it.value === '3'`, `<select multiple name="s"><option selected>2<option selected>1<option>3</select>`, "3 BODY"},
		{"the choice of the reader goes", `<select name="s"><option>1<option>2<option selected>3</select>`, `one('select').value = '2'`, `<select name="s"><option>1<option selected>3</select>`, "3 BODY"},
		{"the first choice is disabled", `<select name="s"><option disabled>1<option>2<option>3</select>`, `one('select').value = '3'`, `<select name="s"><option disabled>1<option selected>2<option>3</select>`, "3 BODY"},
		{"the reader unselects", `<select multiple name="s"><option selected>1<option selected>2</select>`, `one('option').selected = false`, `<select multiple name="s"><option selected>1<option selected>2</select>`, "2 BODY"},
	} {
		s.check(t, tab)
	}
}

// openSent opens a board whose page function a test sets: put shows the page with
// a value in its fields, and reply answers with it.
func openSent(t *testing.T) context.Context {
	t.Helper()
	_, tab := openBoard(t)
	chromedptest.MustDo(t, tab, do(`window.put = (value) => window.__gofastr.setSignal('board', page(value));
		window.reply = (value) => new Response(page(value), { headers: { 'Content-Type': 'text/html; charset=utf-8' } });
		window.one = (name) => el('b', '[name=' + name + ']')`))
	return tab
}

// What a form sent shows what the server made of it, when it took it, and stays
// until then and when it refused.
func TestAnUpdateAfterTheFieldsWereSent(t *testing.T) {
	t.Parallel()
	tab := openSent(t)
	const held = `[...el('b').querySelectorAll('[name]')].map((e) => e.type === 'checkbox' ? e.checked : e.value).join()`
	chromedptest.MustDo(t, tab, do(`window.page = (value) => window.first.replace('Some text', '<form><input name="sent" value="' + value + '"><input name="later" value="' + value + '"><input type="checkbox" name="on"><button type="button" data-cui-rpc="/other" ' + window.more + '>Send</button></form>')`))
	const board = `data-cui-rpc-signal="board"`
	again := func(text string) string {
		return `one('sent').value = '` + text + `'; el('b', 'button[data-cui-rpc]').click()`
	}
	for _, tc := range []struct {
		what, more string
		then       []string
		want       string
	}{
		{"answers", board, []string{`gates[0](reply('X'))`}, "X,X,false"},
		{"answers while the reader types", board, []string{`one('later').value = 'xy'; gates[0](reply('X'))`}, "X,xy,false"},
		{"answers with empty fields", board, []string{`gates[0](reply(''))`}, ",,false"},
		{"answers with empty fields and a message", board + ` data-cui-rpc-success-toast="Sent"`, []string{`gates[0](reply(''))`}, ",,false"},
		{"answers something else, and an update has empty fields", `data-cui-rpc-signal="none"`, []string{`gates[0](reply(''))`, `put('')`}, "x,x,true"},
		{"has not answered", board, []string{`put('')`}, "x,x,true"},
		{"took it, and an update comes before the answer", board, []string{`el('b', 'form').dispatchEvent(new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok: true } })); put('')`}, "x,x,true"},
		{"has not answered three, and an update has the first", board, []string{again("xy"), again("xyz"), `put('x')`}, "xyz,x,true"},
		{"took one but not the next, and an update has the first", `data-cui-rpc-signal="none"`, []string{`gates[0](reply(''))`, again("xy"), `put('x')`}, "xy,x,true"},
		{"took two, and an update has the first", `data-cui-rpc-signal="none"`, []string{again("xy"), `gates[1](reply(''))`, `put('x')`}, "x,x,true"},
		{"has it, and the reader took it back", board, []string{`one('sent').value = ''; put('x')`}, ",x,true"},
		{"refuses it", board, []string{`gates[0](refusal())`, `put('')`}, "x,x,true"},
		{"refuses it after an update", board, []string{`put('')`, `gates[0](refusal())`, `put('')`}, "x,x,true"},
		{"never answers, and another request does", board, []string{`fire('#other')`, `gates[1](reply(''))`}, "x,x,true"},
	} {
		chromedptest.MustDo(t, tab, do(`swap(); window.more = '`+tc.more+`'; hold()`), poll(frames), do(`put('')`), poll(frames),
			do(`one('sent').value = one('later').value = 'x'; one('on').click(); el('b', 'button[data-cui-rpc]').click()`), poll(`gates.length === 1`))
		for _, js := range tc.then {
			chromedptest.MustDo(t, tab, do(js), poll(frames), poll(frames))
		}
		if got := ask(t, tab, held); got != tc.want {
			t.Errorf("when the server %s the fields hold %s, want %s", tc.what, got, tc.want)
		}
	}
	// So does the button the reader chose after the one that was sent.
	chromedptest.MustDo(t, tab, do(`hold(); window.page = (value) => window.first.replace('Some text', '<form>' + ['a', 'b', 'c'].map((one) => '<input type="radio" name="pick" value="' + one + '"' + (one === value ? ' checked' : '') + '>').join('') + '<button type="button" data-cui-rpc="/other" data-cui-rpc-signal="board">Send</button></form>'); put('a')`), poll(frames),
		do(`el('b', '[value=b]').click(); el('b', 'button[data-cui-rpc]').click()`), poll(`gates.length === 1`), do(`el('b', '[value=c]').click(); put('b')`), poll(frames))
	if got := ask(t, tab, `el('b', '[name=pick]:checked').value`); got != "c" {
		t.Errorf("when the reader chose another button since, the one that is on is %s", got)
	}
}

// A file of the same name can be another one.
func TestAnUpdateAfterAFileWasSent(t *testing.T) {
	t.Parallel()
	tab := openSent(t)
	chromedptest.MustDo(t, tab, do(`hold(); window.pick = (text) => { const all = new DataTransfer(); all.items.add(new File([text], 'one.txt', { lastModified: 1 })); one('sent').files = all.files; };
		window.page = () => window.first.replace('Some text', '<form><input type="file" name="sent"><button type="button" data-cui-rpc="/other" data-cui-rpc-signal="board">Send</button></form>'); put()`), poll(frames),
		do(`pick('x'); el('b', 'button[data-cui-rpc]').click()`), poll(`gates.length === 1`), do(`pick('xy'); gates[0](reply())`), poll(frames), poll(frames))
	if got := ask(t, tab, `one('sent').files[0]?.size`); got != "2" {
		t.Errorf("after the answer to the file before it the field holds one of %s bytes", got)
	}
}

// What a form sent says that it was typed again when the server did not take it,
// so that the form asks before the reader leaves.
func TestAnUpdateAfterARefusal(t *testing.T) {
	t.Parallel()
	tab := openSent(t)
	chromedptest.MustDo(t, tab, do(`document.addEventListener('input', () => heard++)`))
	for _, form := range []string{`method="post" action="/other" data-cui-spa`, `data-cui-rpc="/other" data-cui-rpc-method="POST"`} {
		for _, tc := range []struct{ what, then, want string }{
			{"is out", ``, "x,0"}, {"was taken", `gates[0](new Response(''))`, "x,0"}, {"was refused", `gates[0](refusal())`, "x,1"},
		} {
			chromedptest.MustDo(t, tab, do(`swap(); hold(); window.page = (value) => window.first.replace('Some text', '<form `+form+`><input name="sent" value="' + value + '"></form>')`), poll(frames), do(`put('')`), poll(frames),
				do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(tc.then), poll(frames), poll(frames), do(`window.heard = 0; put('')`), poll(frames))
			if got := ask(t, tab, `[one('sent').value, heard]`); got != tc.want {
				t.Errorf("after an update when the save of a form with %s %s the field holds, and says it changed: %s, want %s", form, tc.what, got, tc.want)
			}
		}
	}
}

// The update can come first, and take the form away that would hear of the
// refusal: the one in its place asks before the reader leaves. The answer to a
// form that is gone does not reach the page, so nothing says it was taken either.
func TestARefusalAfterAnUpdate(t *testing.T) {
	t.Parallel()
	tab := openSent(t)
	chromedptest.MustDo(t, tab, do(`document.addEventListener('input', () => heard++)`))
	const asks = `[one('sent').value, one('later').value, !dispatchEvent(new Event('beforeunload', { cancelable: true })), heard]`
	for _, form := range []string{`method="post" action="/other" data-cui-spa`, `data-cui-rpc="/other" data-cui-rpc-method="POST"`} {
		for _, tc := range []struct{ what, then, want string }{
			{"is out", ``, "x,,false,0"},
			{"was refused", `gates[0](refusal())`, "x,,true,1"},
			{"was refused after two updates", `put(''); await new Promise(requestAnimationFrame); gates[0](refusal())`, "x,,true,1"},
			{"was refused, and the update has the text", `put('x'); await new Promise(requestAnimationFrame); gates[0](refusal())`, "x,x,false,0"},
			{"was refused after the reader sent the new form", `one('sent').form.requestSubmit(); while (gates.length < 2) await new Promise(requestAnimationFrame); gates[0](refusal())`, "x,,false,0"},
			{"was refused after the reader reset the new form", `one('sent').form.reset(); gates[0](refusal())`, ",,false,0"},
		} {
			chromedptest.MustDo(t, tab, do(`swap(); hold(); window.page = (value) => window.first.replace('Some text', '<form data-hui-leave-guard `+form+`><input name="sent" value="' + value + '"><input name="later" value="' + value + '"></form>')`), poll(frames), do(`put('')`), poll(`!!window.__gofastr.loadedModules['headless-leaveguard']`), poll(frames),
				do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`put('')`), poll(frames), do(`window.heard = 0; (async () => { `+tc.then+` })()`), poll(frames), poll(frames), poll(frames))
			if got := ask(t, tab, asks); got != tc.want {
				t.Errorf("after an update, when the save of a form with %s %s, the fields hold, the page asks, and the form heard: %s, want %s", form, tc.what, got, tc.want)
			}
			chromedptest.MustDo(t, tab, do(`gates.forEach((go) => go(refusal()))`), poll(frames))
		}
	}
	// The new control can hold less than what was sent.
	chromedptest.MustDo(t, tab, do(`swap(); hold(); window.page = (max) => window.first.replace('Some text', '<form data-hui-leave-guard data-cui-rpc="/other" data-cui-rpc-method="POST"><input type="range" name="sent" value="0" max="' + max + '"><input name="later"></form>'); put(100)`), poll(frames),
		do(`one('sent').value = 20; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`put(10)`), poll(frames), do(`window.heard = 0; gates[0](refusal())`), poll(frames), poll(frames))
	if got := ask(t, tab, asks); got != "10,,true,1" {
		t.Errorf("after an update with a shorter range and a refusal, the fields hold, the page asks, and the form heard: %s", got)
	}
	// The server took it before the update, and its answer ends after that.
	chromedptest.MustDo(t, tab, do(late+`swap(); hold(); window.page = (value) => window.first.replace('Some text', '<form data-hui-leave-guard data-cui-rpc="/other" data-cui-rpc-method="POST"><input name="sent" value="' + value + '"><input name="later"></form>'); put('')`), poll(frames),
		do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`window.taken = 0; document.addEventListener('gofastr:formresult', () => taken++); window.answer = late('ok'); gates[0](answer)`), poll(`taken === 1`),
		do(`put('')`), poll(frames), do(`window.heard = 0; answer.end()`), poll(frames), poll(frames))
	if got := ask(t, tab, asks); got != "x,,false,0" {
		t.Errorf("after an update between the status and the end of an answer, the fields hold, the page asks, and the form heard: %s", got)
	}
	collected := func(when string) {
		for i := 0; i < 20 && ask(t, tab, `!!old.deref()`) == "true"; i++ {
			chromedptest.MustDo(t, tab, poll(`new Promise((r) => setTimeout(() => r(true), 100))`), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
		}
		if got := ask(t, tab, `!!old.deref()`); got != "false" {
			t.Errorf("%s the page holds on to a field of a board before", when)
		}
	}
	// A form around the board stays, but its fields are new, so the runtime does
	// not say that the server took them.
	chromedptest.MustDo(t, tab, do(`hold(); const region = document.querySelector('#region'), form = document.createElement('form'); form.method = 'post'; form.action = '/other'; form.setAttribute('data-cui-spa', ''); region.before(form); form.append(region);
		window.page = (value) => window.first.replace('Some text', '<input name="sent" value="' + value + '">'); put('')`), poll(frames), do(`one('sent').value = 'x'; one('sent').form.requestSubmit()`), poll(`gates.length === 1`), do(`put('')`), poll(frames),
		do(`window.old = new WeakRef(one('sent')); put('')`), poll(frames))
	collected("while a save is out")
	chromedptest.MustDo(t, tab, do(`window.old = new WeakRef(one('sent')); window.heard = 0; gates[0](new Response(''))`), poll(frames), poll(frames))
	if got := ask(t, tab, `[one('sent').value, heard]`); got != "x,1" {
		t.Errorf("after the save of a form around the board the field holds, and says it changed: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`put('')`), poll(frames))
	collected("after a save")
	// One that saves as the reader types is not sent again.
	_, tab = openFields(t)
	chromedptest.MustDo(t, tab, do(`hold(); el('a', 'input').focus()`), write("no"), poll(`gates.length === 1`), do(`swap()`), poll(frames), do(`gates[0](refusal())`), poll(pause), poll(pause))
	if got := ask(t, tab, `[`+text+`, gates.length]`); got != "no,1" {
		t.Errorf("a field that saves as the reader types holds, and was sent so often: %s", got)
	}
}

// A form around the board stays, and its message holds up the end of its request.
func TestAnAnswerToAFormAroundTheBoard(t *testing.T) {
	t.Parallel()
	tab := openSent(t)
	chromedptest.MustDo(t, tab, do(`hold(); const form = document.createElement('form'), region = document.querySelector('#region'); form.id = 'around'; region.before(form); form.append(region);
		for (const [name, value] of [['rpc', '/other'], ['rpc-method', 'POST'], ['rpc-signal', 'board'], ['rpc-success-toast', 'Sent']]) form.setAttribute('data-cui-' + name, value);
		window.page = (value) => window.first.replace('Some text', '<input name="sent" value="' + value + '"><button id="add" type="button" data-cui-rpc="/other" data-cui-rpc-signal="board" data-cui-rpc-success-toast="Sent">Add</button>')`))
	for _, by := range []string{"#around", "#add"} {
		chromedptest.MustDo(t, tab, do(`hold(); put('')`), poll(frames), do(`one('sent').value = 'x'; fire('`+by+`')`), poll(`gates.length === 1`), do(`gates[0](reply(''))`), poll(frames), poll(frames))
		if got := ask(t, tab, `one('sent').value`); got != "" {
			t.Errorf("after the answer to %s in a form around the board, which empties the field, that holds %s", by, got)
		}
	}
}

// A field that saves as the reader types keeps what they typed while a save is
// on its way, and a form around the board saves once.
func TestAnUpdateDuringASave(t *testing.T) {
	t.Parallel()
	f, tab := openFields(t)
	chromedptest.MustDo(t, tab, do(`hold(); el('a', 'input').focus()`), write("hel"), poll(`gates.length === 1`), do(`swap()`), poll(frames))
	if got := ask(t, tab, `[`+text+`, document.activeElement === el('a', 'input')]`); got != "hel,true" {
		t.Errorf("after an update during the save the field holds %s", got)
	}
	// The update can have the first letters already.
	chromedptest.MustDo(t, tab, write("lo"), do(`swap((html) => html.replace('name="text"', 'name="text" value="hel"'))`), poll(frames))
	if got := ask(t, tab, `[`+text+`, el('a', 'input').defaultValue]`); got != "hello,hel" {
		t.Errorf("after an update with the first letters the field holds %s", got)
	}
	chromedptest.MustDo(t, tab, poll(`gates.length === 2`), do(`gates[1]()`), poll(`el('a', 'input').defaultValue === 'hello'`))
	if got := f.said(); got != `"hello"` {
		t.Errorf("the server was asked for %s", got)
	}
	// Nothing holds on to the board that a value was sent from.
	chromedptest.MustDo(t, tab, do(`window.first = document.querySelector('#region').innerHTML; window.old = new WeakRef(document.querySelector('canvas')); el('a', 'input').select()`), write("no"), poll(`gates.length === 3`), do(`gates[2](refusal())`), poll(frames), do(`swap()`), poll(frames), do(`swap()`))
	for i := 0; i < 20 && ask(t, tab, `!!old.deref()`) == "true"; i++ {
		chromedptest.MustDo(t, tab, poll(`new Promise((r) => setTimeout(() => r(true), 100))`), chromedptest.Send(heapprofiler.CollectGarbage, cdp.Empty{}))
	}
	chromedptest.MustDo(t, tab, poll(pause))
	if got := ask(t, tab, `[`+text+`, !!old.deref(), gates.length]`); got != "no,false,3" {
		t.Errorf("after a refusal and two updates the field holds, the page holds the old board, and saves went out: %s", got)
	}
	chromedptest.MustDo(t, tab, do(`window.__gofastr.fetch = real; const live = el('a', '[data-cui-rpc]').cloneNode(false), region = document.querySelector('#region'); live.setAttribute('data-cui-rpc', '/other'); live.setAttribute('data-cui-rpc-method', 'GET'); region.before(live); live.append(region); el('b', '[name=plain]').focus()`),
		write("x"), poll(`el('b', '[name=plain]').value === ''`), poll(pause), poll(pause))
	if got := f.said(); got != `"hello", other` {
		t.Errorf("a form around the board makes the server hear %s", got)
	}
}
