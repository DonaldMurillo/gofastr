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
		{ID: "b", Label: "Second", X: 400, Y: f.b},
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
)

// A field that saves as the reader types saves all of it, whatever answer comes
// while they do.
func TestAnUpdateWhileTyping(t *testing.T) {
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
	// The answer to another control takes the place of its own.
	chromedptest.MustDo(t, tab, do(`el('a', 'input').focus()`), write("?"), poll(`gates.length === 5`), do(`fire('#other')`), poll(`gates.length === 6`), do(`gates[5]()`), poll(`gates.length === 7`), do(`gates[6]()`), poll(`el('a', 'input').defaultValue === '?hello!'`))
	if got := f.said(); !strings.HasSuffix(got, `"hello!", other, "?hello!"`) {
		t.Errorf("the server was asked for %s", got)
	}
	// What the server refused stays, and is not sent again.
	chromedptest.MustDo(t, tab, do(`window.__gofastr.fetch = real; el('a', 'input').select()`), write("no"), poll(pause), down, poll(`el('b').dataset.fuiBoardAt === '400 80'`), poll(pause))
	if got := ask(t, tab, text); got != "no" || !strings.HasSuffix(f.said(), `"no", b to 80`) {
		t.Errorf("after a refusal and a move the field holds %s, and the server was asked for %s", got, f.said())
	}
}

// A picker keeps what the reader picked, and submits what it shows.
func TestAnUpdateKeepsWhatIsPicked(t *testing.T) {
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

// Fields are told apart by their id, and then by their place among the ones of
// their name. When one of those came or went nobody knows which is which.
func TestAnUpdateFindsTheField(t *testing.T) {
	_, tab := openBoard(t)
	const held = `[...el('b').querySelectorAll('[name]')].map((e) => e.type === 'checkbox' || e.type === 'radio' ? e.value + e.checked : e.value).join() + ' ' + (document.activeElement.id || document.activeElement.name || document.activeElement.tagName)`
	for _, tc := range []struct{ what, from, does, to, want string }{
		{"a row above goes", `<input name="n" id="n1" value="1"><input name="n" id="n2" value="1">`, `one('#n2').value = '25'; one('#n2').focus()`, `<input name="n" id="n2" value="1">`, "25 n2"},
		{"a row above comes", `<input name="n" id="n1" value="1">`, `one('#n1').value = '25'; one('#n1').focus()`, `<input name="n" id="n0" value="1"><input name="n" id="n1" value="1">`, "1,25 n1"},
		{"a row without an id goes", `<input name="n" value="1"><input name="n" value="1">`, `one('[name]:last-of-type').value = '25'; one('[name]:last-of-type').focus()`, `<input name="n" value="1">`, "1 DIV"},
		{"an option comes first", `<input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, `one('[value=b]').click(); one('[value=b]').focus()`, `<input type="radio" name="r" value="z"><input type="radio" name="r" value="a"><input type="radio" name="r" value="b">`, "zfalse,afalse,btrue r"},
		{"a box beside its hidden field", `<input type="hidden" name="on" value="0"><input type="checkbox" name="on" value="1">`, `one('[type=checkbox]').click()`, `<input type="checkbox" name="on" value="1"><input type="hidden" name="on" value="0">`, "1true,0 BODY"},
		{"the server chooses another", `<select name="s"><option>1<option>2<option>3</select>`, `one('select').value = '2'`, `<select name="s"><option>1<option>2<option selected>3</select>`, "3 BODY"},
		{"the server has other choices", `<select name="s"><option>1<option>2</select>`, `one('select').value = '2'`, `<select name="s"><option>0<option>1<option>2</select>`, "0 BODY"},
		{"the first choice is disabled", `<select name="s"><option disabled>1<option>2<option>3</select>`, ``, `<select name="s"><option disabled>1<option selected>2<option>3</select>`, "2 BODY"},
		{"the reader unselects", `<select multiple name="s"><option selected>1<option selected>2</select>`, `one('option').selected = false`, `<select multiple name="s"><option selected>1<option selected>2</select>`, "2 BODY"},
		{"a script fills in a hidden field", `<input type="hidden" name="h" value="1">`, `one('input').value = '2'`, `<input type="hidden" name="h" value="1">`, "2 BODY"},
		{"the server sent no value for a slider", `<input type="range" name="k">`, `window.heard = 0; document.addEventListener('input', () => heard++)`, `<input type="range" name="k">`, "50 BODY"},
	} {
		put := func(fields string) chromedp.Action[chromedp.Void] {
			return do(`swap((html) => html.replace('Some text', '` + fields + `'))`)
		}
		chromedptest.MustDo(t, tab, do(`document.activeElement.blur(); window.one = (s) => el('b', s)`), do(`document.querySelector('#region').replaceChildren()`), poll(frames), put(tc.from), poll(`!!el('b').style.left`), do(tc.does), put(tc.to), poll(frames))
		if got := ask(t, tab, held); got != tc.want {
			t.Errorf("when %s the fields hold %s, want %s", tc.what, got, tc.want)
		}
	}
	if got := ask(t, tab, `heard`); got != "0" {
		t.Errorf("a field nobody touched says it changed %s times", got)
	}
	// The answer to a button of a form is the answer to its fields too.
	chromedptest.MustDo(t, tab, do(`hold(); window.put = () => swap((html) => html.replace('Some text', '<form><input name="sent"><input name="later"><button type="button" data-cui-rpc="/other" data-cui-rpc-signal="board">Send</button></form>')); put()`),
		do(`one('[name=sent]').value = one('[name=later]').value = 'x'; one('button[data-cui-rpc]').click()`), poll(`gates.length === 1`), do(`one('[name=later]').value = 'xy'; put()`), poll(frames))
	if got := ask(t, tab, held); got != ",xy BODY" {
		t.Errorf("after the answer to a button its fields hold %s", got)
	}
	// A chosen file stays chosen.
	chromedptest.MustDo(t, tab, do(`window.put = () => swap((html) => html.replace('Some text', '<input type="file" name="f">')); put()`),
		do(`const files = new DataTransfer(); files.items.add(new File(['x'], 'one.txt')); one('input').files = files.files; put()`), poll(frames))
	if got := ask(t, tab, `one('input').files[0]?.name`); got != "one.txt" {
		t.Errorf("after an update the file field holds %s", got)
	}
}
