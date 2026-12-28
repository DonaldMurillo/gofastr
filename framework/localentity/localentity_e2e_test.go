package localentity_test

import (
	"context"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	uiapp "github.com/DonaldMurillo/gofastr/core-ui/app"
	"github.com/DonaldMurillo/gofastr/core-ui/component"
	"github.com/DonaldMurillo/gofastr/core-ui/html"
	"github.com/DonaldMurillo/gofastr/core-ui/localdb"
	"github.com/DonaldMurillo/gofastr/core/render"
	"github.com/DonaldMurillo/gofastr/core/schema"
	"github.com/DonaldMurillo/gofastr/framework"
	"github.com/DonaldMurillo/gofastr/framework/localentity"
	"github.com/DonaldMurillo/gofastr/framework/ui"
	"github.com/DonaldMurillo/gofastr/framework/uihost"
	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
)

func max(n float64) *float64 { return &n }

var (
	e2eDB = localdb.New("localentity-e2e")
	notes = localentity.Define(e2eDB, "notes", []schema.Field{
		{Name: "title", Type: schema.String, Required: true, Max: max(3)},
		{Name: "memo", Type: schema.Text},
		{Name: "starred", Type: schema.Bool},
		{Name: "visible", Type: schema.Bool, Default: true},
		{Name: "code", Type: schema.String, Pattern: `^[A-Z]{2}$`},
		{Name: "due", Type: schema.Date},
		{Name: "at", Type: schema.Timestamp},
		{Name: "when", Type: schema.Timestamp},
	})
	pins   = localentity.Define(e2eDB, "pins", []schema.Field{{Name: "label", Type: schema.String, Required: true}})
	prices = localentity.Define(e2eDB, "prices", []schema.Field{{Name: "price", Type: schema.Float}})
	dials  = localentity.Define(e2eDB, "dials", []schema.Field{
		{Name: "r", Type: schema.Float}, {Name: "s", Type: schema.Float},
		{Name: "k", Type: schema.Float}, {Name: "h", Type: schema.Float},
	})
)

const noteForm = "note-form"

func form(ctx context.Context) render.HTML {
	return notes.Form(noteForm, ui.Form(ui.FormConfig{Action: "/", Method: "POST", HideSubmit: true, Ctx: ctx},
		ui.TextField(ui.TextFieldConfig{Name: "title", Label: "Title", ID: "f-title"}),
		ui.TextField(ui.TextFieldConfig{Name: "memo", Label: "Memo", ID: "f-memo"}),
		ui.Checkbox(ui.ToggleConfig{Name: "starred", Label: "Starred", ID: "f-starred", Value: "yes"}),
		ui.Checkbox(ui.ToggleConfig{Name: "visible", Label: "Visible", ID: "f-visible", Value: "1", Checked: true}),
		ui.TextField(ui.TextFieldConfig{Name: "code", Label: "Code", ID: "f-code"}),
		ui.TextField(ui.TextFieldConfig{Name: "due", Label: "Due", ID: "f-due"}),
		ui.TextField(ui.TextFieldConfig{Name: "at", Label: "At", ID: "f-at"}),
		ui.DateTimeField(ui.DateTimeFieldConfig{Name: "when", Label: "When", ID: "f-when"}),
		ui.Button(ui.ButtonConfig{Label: "Save", Type: "submit"}),
		ui.Button(ui.ButtonConfig{Label: "Clear", Type: "reset"}),
	))
}

type fullScreen struct{ component.ContextOnly }

func (fullScreen) RenderCtx(ctx context.Context) render.HTML {
	l := notes.List(localentity.ListConfig{})
	p := pins.List(localentity.ListConfig{})
	// A pins list the test inserts later, while the database is failing.
	late := html.Template(html.TemplateConfig{ID: "late-pins"}, ui.Stack(ui.StackConfig{}, p.Render(
		p.Row(func(r localentity.Row) render.HTML { return ui.Card(ui.CardConfig{}, r.Text("label")) }),
		p.Empty(ui.EmptyState(ui.EmptyStateConfig{Title: "No pins"})),
	)))
	return ui.Stack(ui.StackConfig{}, late, form(ctx), notes.Count(), ui.Stack(ui.StackConfig{}, l.Render(
		l.Row(func(r localentity.Row) render.HTML {
			return ui.Card(ui.CardConfig{HeadingContent: r.Text("title")},
				r.Text("memo"),
				r.Edit(noteForm, ui.Button(ui.ButtonConfig{Label: "Edit", Type: "button"})),
				r.Delete(ui.Button(ui.ButtonConfig{Label: "Delete", Type: "button"})))
		}),
		l.Empty(ui.EmptyState(ui.EmptyStateConfig{Title: "Nothing"})),
	)))
}

// partialScreen's form has no control for the Required title.
type partialScreen struct{ component.ContextOnly }

func (partialScreen) RenderCtx(ctx context.Context) render.HTML {
	return notes.Form("partial-form", ui.Form(ui.FormConfig{Action: "/", Method: "POST", HideSubmit: true, Ctx: ctx},
		ui.TextField(ui.TextFieldConfig{Name: "memo", Label: "Memo", ID: "p-memo"}),
		ui.Button(ui.ButtonConfig{Label: "Save", Type: "submit"}),
	))
}

// priceScreen's number field is a text control, where the reader
// types the digits their own way.
type priceScreen struct{ component.ContextOnly }

func (priceScreen) RenderCtx(ctx context.Context) render.HTML {
	return prices.Form("price-form", ui.Form(ui.FormConfig{Action: "/", Method: "POST", HideSubmit: true, Ctx: ctx},
		ui.TextField(ui.TextFieldConfig{Name: "price", Label: "Price", ID: "f-price"}),
		ui.Button(ui.ButtonConfig{Label: "Save", Type: "submit"}),
	))
}

// dialScreen holds a Float in each control the browser hands over in
// its own dot-decimal spelling: a range, a select, radios and a hidden
// input.
type dialScreen struct{ component.ContextOnly }

func (dialScreen) RenderCtx(ctx context.Context) render.HTML {
	return dials.Form("dial-form", ui.Form(ui.FormConfig{Action: "/", Method: "POST", HideSubmit: true, Ctx: ctx},
		html.Input(html.InputConfig{Type: "range", Name: "r", ID: "f-r", ExtraAttrs: html.Attrs{"min": "0", "max": "1", "step": "0.1", "aria-label": "R"}}),
		ui.Select(ui.SelectConfig{Name: "s", Label: "S", ID: "f-s", Options: []ui.SelectOption{{Value: "0.5", Text: "a"}, {Value: "1.5", Text: "b"}}}),
		ui.RadioGroup(ui.RadioGroupConfig{Name: "k", Legend: "K", Options: []ui.RadioGroupOption{{Value: "0.125", Label: "a"}, {Value: "0.25", Label: "b"}}}),
		html.Input(html.InputConfig{Type: "hidden", Name: "h", ID: "f-h"}),
		ui.Button(ui.ButtonConfig{Label: "Save", Type: "submit"}),
	))
}

type formOnlyScreen struct{ component.ContextOnly }

func (formOnlyScreen) RenderCtx(ctx context.Context) render.HTML { return form(ctx) }

func startHost(t *testing.T) string {
	t.Helper()
	site := uiapp.NewApp("localentity-e2e")
	site.RegisterScreen(uiapp.NewScreen("/", &fullScreen{}), nil)
	site.RegisterScreen(uiapp.NewScreen("/form", &formOnlyScreen{}), nil)
	site.RegisterScreen(uiapp.NewScreen("/partial", &partialScreen{}), nil)
	site.RegisterScreen(uiapp.NewScreen("/price", &priceScreen{}), nil)
	site.RegisterScreen(uiapp.NewScreen("/dials", &dialScreen{}), nil)
	app := framework.NewApp(framework.WithConfig(framework.AppConfig{Name: "localentity-e2e"}))
	app.Mount(uihost.New(site))
	srv := httptest.NewServer(app.Router())
	t.Cleanup(srv.Close)
	return srv.URL
}

// records reads the store straight from IndexedDB, oldest first.
func records(t *testing.T, ctx context.Context) []map[string]any {
	t.Helper()
	var out []map[string]any
	if err := chromedp.Do(ctx, chromedptest.EvalInto(
		`__gofastr.localdb.open('localentity-e2e').then((db) => db.list('notes', { index: 'by_created_at' }))`, &out, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatalf("read records: %v", err)
	}
	return out
}

func poll(js string) chromedp.Action[chromedp.Void] {
	return chromedp.Poll[chromedp.Void](js, chromedp.WithPollingInterval(25*time.Millisecond), chromedp.WithPollingTimeout(10*time.Second))
}

func submit() chromedp.Action[chromedp.Void] {
	return chromedp.Click(chromedp.CSS(`#` + noteForm + ` button[type=submit]`))
}

// save submits a form whose save succeeds and waits for the list to
// draw it. Every write replaces the list's rows a moment after the
// commit, so a row control clicked before then can be detached
// between chromedp finding it and clicking it ("Could not find node
// with given id"). The rows on screen are marked first, and the save
// is done once a row without the mark is there.
func save() chromedp.Action[chromedp.Void] {
	return chromedp.Steps(
		chromedp.Evaluate[chromedp.Void](`document.querySelectorAll('[data-fui-local-item]').forEach((n) => n.setAttribute('data-test-drawn', ''))`),
		submit(),
		poll(`!!document.querySelector('[data-fui-local-item]:not([data-test-drawn])')`),
	)
}

func countIs(n int) chromedp.Action[chromedp.Void] {
	return poll(`(document.querySelector('[data-fui-local-count]') || {}).textContent === '` + strconv.Itoa(n) + `'`)
}

func TestLocalEntityFormsInBrowser(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Do(tab, chromedp.Navigate(base+"/"), countIs(0)); err != nil {
		t.Fatalf("load: %v", err)
	}

	localCreateThenEditEmpties(t, tab)
	localEditKeepsDisabledControls(t, tab)
	localDatesAreStoredStrictly(t, tab)
	localDoubleSubmitSavesOnce(t, tab)
	localPatternRefusesSave(t, tab)
	localEditOfDeletedRecordSavesNew(t, tab)
	localFormOnlyTabReachesTheList(t, tab, base)
	localFailedReadKeepsRows(t, tab)
	localListRearmsAfterFailedOpen(t, tab)
	localRequiredWithoutControlCannotCreate(t, tab, base)
}

func localCreateThenEditEmpties(t *testing.T, tab context.Context) {
	// Create: a checkbox whose value is "yes" saves true; a true
	// default whose box stays checked saves true; three emoji fit
	// Max 3 (code points, as core/schema counts).
	if err := chromedp.Do(tab,
		chromedp.SetValue(chromedp.CSS(`#f-title`), "🐉🐉🐉"),
		chromedp.SetValue(chromedp.CSS(`#f-memo`), "first"),
		chromedp.Click(chromedp.CSS(`#f-starred`)),
		save(), countIs(1),
	); err != nil {
		t.Fatalf("create: %v", err)
	}
	r := records(t, tab)[0]
	if r["title"] != "🐉🐉🐉" || r["starred"] != true || r["visible"] != true || r["memo"] != "first" {
		t.Fatalf("created = %v", r)
	}

	// Edit: empty the optional memo and uncheck both boxes. Each must
	// change: the memo goes away, both bools save false (a true
	// Default never overrides an unchecked box).
	if err := chromedp.Do(tab,
		chromedp.Click(chromedp.CSS(`[data-fui-local-item] [data-fui-local-edit] button`)),
		poll(`document.querySelector('#f-memo').value === 'first'`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#f-memo').value = ''`),
		chromedp.Click(chromedp.CSS(`#f-starred`)),
		chromedp.Click(chromedp.CSS(`#f-visible`)),
		save(),
		poll(`document.querySelector('#f-title').value === ''`),
	); err != nil {
		t.Fatalf("edit: %v", err)
	}
	all := records(t, tab)
	if len(all) != 1 {
		t.Fatalf("an edit created a record: %v", all)
	}
	if _, has := all[0]["memo"]; has || all[0]["starred"] != false || all[0]["visible"] != false {
		t.Fatalf("after clearing memo and unchecking both boxes: %v", all[0])
	}

	// The embed frame's navigation guard passes forms the runtime
	// marks as script-handled; the module marks its forms so.
	var enctype string
	if err := chromedp.Do(tab, chromedptest.EvalInto(`document.querySelector('#`+noteForm+` form').getAttribute('enctype')`, &enctype)); err != nil || enctype != "application/json" {
		t.Fatalf("local form enctype = %q (%v), want application/json", enctype, err)
	}
}

func localEditKeepsDisabledControls(t *testing.T, tab context.Context) {
	// Disabled controls are not "emptied": an edit with memo and the
	// checked visible box disabled keeps both stored values.
	if err := chromedp.Do(tab,
		chromedp.Click(chromedp.CSS(`[data-fui-local-item] [data-fui-local-edit] button`)),
		poll(`document.querySelector('#f-title').value === '🐉🐉🐉'`),
		chromedp.SetValue(chromedp.CSS(`#f-memo`), "kept"),
		chromedp.Click(chromedp.CSS(`#f-visible`)),
		save(),
		poll(`document.querySelector('#f-title').value === ''`),
		chromedp.Click(chromedp.CSS(`[data-fui-local-item] [data-fui-local-edit] button`)),
		poll(`document.querySelector('#f-memo').value === 'kept'`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#f-memo').disabled = true; document.querySelector('#f-visible').disabled = true;`),
		chromedp.SetValue(chromedp.CSS(`#f-title`), "abc"),
		save(),
		poll(`document.querySelector('#f-title').value === ''`),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#f-memo').disabled = false; document.querySelector('#f-visible').disabled = false;`),
	); err != nil {
		t.Fatalf("disabled controls: %v", err)
	}
	if r := records(t, tab)[0]; r["title"] != "abc" || r["memo"] != "kept" || r["visible"] != true {
		t.Fatalf("an edit with disabled controls changed them: %v", r)
	}
}

func localDatesAreStoredStrictly(t *testing.T, tab context.Context) {
	// Dates must be real calendar dates; a datetime-local value is
	// stored as RFC 3339 UTC.
	if err := chromedp.Do(tab,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#`+noteForm+` form').noValidate = true`),
		chromedp.SetValue(chromedp.CSS(`#f-title`), "d1"),
		chromedp.SetValue(chromedp.CSS(`#f-due`), "2024-02-31"),
		submit(),
		poll(`!!document.querySelector('#f-due[aria-invalid="true"]')`),
		chromedp.SetValue(chromedp.CSS(`#f-due`), "2024-02-29"),
		chromedp.SetValue(chromedp.CSS(`#f-at`), "2024-05-01T14:30"),
		save(), countIs(2),
	); err != nil {
		t.Fatalf("dates: %v", err)
	}
	var stamp map[string]any
	if err := chromedp.Do(tab, chromedptest.EvalInto(`__gofastr.localdb.open('localentity-e2e').then((db) => db.list('notes')).then((all) => all.find((r) => r.title === 'd1'))`, &stamp, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	at, _ := stamp["at"].(string)
	if stamp["due"] != "2024-02-29" || len(at) != len("2024-05-01T14:30:00.000Z") || at[len(at)-1] != 'Z' {
		t.Fatalf("stored due/at = %v / %v, want the date as given and the time as RFC 3339 UTC", stamp["due"], stamp["at"])
	}
}

func localDoubleSubmitSavesOnce(t *testing.T, tab context.Context) {
	// Two submits before the first save resets the form save once.
	if err := chromedp.Do(tab,
		chromedp.SetValue(chromedp.CSS(`#f-title`), "dup"),
		chromedp.Evaluate[chromedp.Void](`(() => { const f = document.querySelector('#`+noteForm+` form'); f.requestSubmit(); f.requestSubmit(); })()`),
		countIs(3),
		chromedp.Sleep(300*time.Millisecond),
	); err != nil {
		t.Fatalf("double submit: %v", err)
	}
	dups := 0
	for _, r := range records(t, tab) {
		if r["title"] == "dup" {
			dups++
		}
	}
	if dups != 1 {
		t.Fatalf("a double submit saved %d records", dups)
	}
	if err := chromedp.Do(tab, chromedp.Click(chromedp.CSS(`#`+noteForm+` button[type=reset]`))); err != nil {
		t.Fatal(err)
	}
	// Leave one record for the steps below, as they expect.
	if err := chromedp.Do(tab, chromedp.Evaluate[chromedp.Void](`__gofastr.localdb.open('localentity-e2e').then(async (db) => {
		for (const r of await db.list('notes')) if (r.title !== 'abc') await db.delete('notes', r.id);
	})`, chromedp.EvalAwaitPromise), countIs(1)); err != nil {
		t.Fatal(err)
	}
}

func localPatternRefusesSave(t *testing.T, tab context.Context) {
	// Pattern: a value the pattern refuses never saves.
	if err := chromedp.Do(tab,
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#`+noteForm+` form').noValidate = true`),
		chromedp.SetValue(chromedp.CSS(`#f-title`), "ok"),
		chromedp.SetValue(chromedp.CSS(`#f-code`), "abc"),
		submit(),
		poll(`!!document.querySelector('#f-code[aria-invalid="true"]')`),
		chromedp.Click(chromedp.CSS(`#`+noteForm+` button[type=reset]`)),
	); err != nil {
		t.Fatalf("pattern: %v", err)
	}
	if n := len(records(t, tab)); n != 1 {
		t.Fatalf("a value the pattern refuses was saved: %d records", n)
	}
}

func localEditOfDeletedRecordSavesNew(t *testing.T, tab context.Context) {
	// Edit a record, then delete it before saving: the save keeps the
	// visitor's words as a new record instead of failing forever.
	if err := chromedp.Do(tab,
		chromedp.Click(chromedp.CSS(`[data-fui-local-item] [data-fui-local-edit] button`)),
		poll(`document.querySelector('[data-fui-local-form]').hasAttribute('data-fui-local-editing')`),
		chromedp.Click(chromedp.CSS(`[data-fui-local-item] [data-fui-local-delete] button`)),
		countIs(0),
		chromedp.SetValue(chromedp.CSS(`#f-title`), "new"),
		save(), countIs(1),
	); err != nil {
		t.Fatalf("edit of a deleted record: %v", err)
	}
	var editing bool
	if err := chromedp.Do(tab, chromedptest.EvalInto(`document.querySelector('[data-fui-local-form]').hasAttribute('data-fui-local-editing')`, &editing)); err != nil || editing {
		t.Fatalf("the form is still editing a record that no longer exists (%v)", err)
	}
	if got := records(t, tab); len(got) != 1 || got[0]["title"] != "new" {
		t.Fatalf("records = %v", got)
	}
}

func localFormOnlyTabReachesTheList(t *testing.T, tab context.Context, base string) {
	// A tab that only shows the form (it watches nothing) still
	// reaches this tab's list.
	formTab, cancel := chromedp.NewContext(tab)
	t.Cleanup(cancel)
	if err := chromedp.Do(formTab,
		bringToFront(formTab),
		chromedp.Navigate(base+"/form"),
		chromedp.WaitVisible(chromedp.CSS(`#f-title`)),
		chromedp.SetValue(chromedp.CSS(`#f-title`), "far"),
		submit(),
		poll(`document.querySelector('#f-title').value === ''`),
	); err != nil {
		t.Fatalf("form-only tab: %v", err)
	}
	if err := chromedp.Do(tab, bringToFront(tab), countIs(2)); err != nil {
		t.Fatalf("the list tab never heard the form-only tab's save: %v", err)
	}
}

func localFailedReadKeepsRows(t *testing.T, tab context.Context) {
	// A failed read keeps the rows on screen and says so.
	if err := chromedp.Do(tab,
		poll(`document.querySelectorAll('[data-fui-local-item][data-fui-local-key]').length === 2`),
		chromedp.Evaluate[chromedp.Void](`window.__realOpen = __gofastr.localdb.open; __gofastr.localdb.open = () => Promise.reject(Object.assign(new Error('x'), { code: 'closed' }));
			new BroadcastChannel('gofastr.localdb.localentity-e2e').postMessage({ v: 1, changes: [{ store: 'notes', op: 'put', key: 'x' }] });`),
		poll(`document.querySelector('[data-fui-local-list]').getAttribute('data-fui-local-state') === 'closed'`),
	); err != nil {
		t.Fatalf("failed read: %v", err)
	}
	var rows int
	var empty bool
	if err := chromedp.Do(tab,
		chromedptest.EvalInto(`document.querySelectorAll('[data-fui-local-item][data-fui-local-key]').length`, &rows),
		chromedptest.EvalInto(`!!document.querySelector('[data-fui-local-item="empty"]')`, &empty),
	); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || empty {
		t.Fatalf("a failed read changed the list: %d rows, empty state %v", rows, empty)
	}
}

func localListRearmsAfterFailedOpen(t *testing.T, tab context.Context) {
	// A list that arrives while the database will not open gets no
	// watch. Once it opens again, the next arrival pass re-arms the
	// watch: the list renders, and later writes refresh it.
	pinCards := `document.querySelectorAll('[data-fui-local-list="localentity-e2e/pins"] > [data-fui-local-item][data-fui-local-key]').length`
	if err := chromedp.Do(tab,
		chromedp.Evaluate[chromedp.Void](`document.body.appendChild(document.getElementById('late-pins').content.cloneNode(true)); __gofastr._moduleScanners.localentity(document.body)`),
		poll(`document.querySelector('[data-fui-local-list="localentity-e2e/pins"]').getAttribute('data-fui-local-state') === 'closed'`),
		chromedp.Evaluate[chromedp.Void](`__gofastr.localdb.open = window.__realOpen`),
		chromedp.Evaluate[chromedp.Void](`window.__realOpen('localentity-e2e').then((db) => db.put('pins', { label: 'one', created_at: '2030-01-01T00:00:00Z', updated_at: '2030-01-01T00:00:00Z' }))`, chromedp.EvalAwaitPromise),
		chromedp.Evaluate[chromedp.Void](`__gofastr._moduleScanners.localentity(document.body)`),
		poll(pinCards+` === 1`),
		chromedp.Evaluate[chromedp.Void](`window.__realOpen('localentity-e2e').then((db) => db.put('pins', { label: 'two', created_at: '2030-01-02T00:00:00Z', updated_at: '2030-01-02T00:00:00Z' }))`, chromedp.EvalAwaitPromise),
		poll(pinCards+` === 2`),
	); err != nil {
		t.Fatalf("a list bound while the database failed never recovered: %v", err)
	}
}

func localRequiredWithoutControlCannotCreate(t *testing.T, tab context.Context, base string) {
	// A form with no control for a Required field cannot create.
	partial, cancelP := chromedp.NewContext(tab)
	t.Cleanup(cancelP)
	if err := chromedp.Do(partial,
		bringToFront(partial),
		chromedp.Navigate(base+"/partial"),
		chromedp.WaitVisible(chromedp.CSS(`#p-memo`)),
		chromedp.SetValue(chromedp.CSS(`#p-memo`), "orphan"),
		chromedp.Click(chromedp.CSS(`#partial-form button[type=submit]`)),
		poll(`document.body.textContent.includes('This field is required. (title)')`),
	); err != nil {
		t.Fatalf("required field without a control: %v", err)
	}
	for _, r := range records(t, partial) {
		if r["memo"] == "orphan" {
			t.Fatalf("a record without its Required title was created: %v", r)
		}
	}
}

// bringToFront activates ctx's tab, so its page clock runs.
func bringToFront(ctx context.Context) chromedp.Action[chromedp.Void] {
	return chromedp.Func(func(c context.Context, _ *chromedp.Target) error {
		return chromedp.Do(c, chromedptest.Send(target.ActivateTarget, target.ActivateTargetParams{TargetID: chromedp.FromContext(ctx).Target.TargetID}))
	})
}

// A datetime-local control shows minutes. Fill wrote the stored stamp at
// that precision and save wrote the control back, so an edit that never
// touched it truncated 14:30:45.123 to 14:30:00 (2026-10-27 H7). An
// untouched control keeps the stored value; a changed one saves the new
// one.
func TestUntouchedDateTimeKeepsSeconds(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	const stored = "2024-05-01T14:30:45.123Z"
	edit := chromedp.Evaluate[chromedp.Void](`Array.from(document.querySelectorAll('[data-fui-local-item]'))
		.find((n) => n.textContent.includes('s1')).querySelector('[data-fui-local-edit] button').click()`)
	if err := chromedp.Do(tab,
		chromedp.Navigate(base+"/"),
		chromedp.Evaluate[chromedp.Void](`__gofastr.localdb.open('localentity-e2e').then((db) => db.put('notes', {
			id: 's1', title: 's1', when: '`+stored+`',
			created_at: '2024-01-01T00:00:00.000Z', updated_at: '2024-01-01T00:00:00.000Z' }))`, chromedp.EvalAwaitPromise),
		poll(`Array.from(document.querySelectorAll('[data-fui-local-item]')).some((n) => n.textContent.includes('s1'))`),
		edit,
		poll(`document.querySelector('#f-when').value !== ''`),
		save(),
	); err != nil {
		t.Fatalf("edit untouched: %v", err)
	}
	when := func() string {
		var rec map[string]any
		if err := chromedp.Do(tab, chromedptest.EvalInto(`__gofastr.localdb.open('localentity-e2e').then((db) => db.get('notes', 's1'))`, &rec, chromedp.EvalAwaitPromise)); err != nil {
			t.Fatal(err)
		}
		s, _ := rec["when"].(string)
		return s
	}
	if got := when(); got != stored {
		t.Fatalf("untouched when saved as %q, want %q", got, stored)
	}

	var want string
	if err := chromedp.Do(tab,
		edit,
		poll(`document.querySelector('#f-when').value !== ''`),
		chromedp.SetValue(chromedp.CSS(`#f-when`), "2024-05-01T15:00"),
		chromedptest.EvalInto(`new Date('2024-05-01T15:00').toISOString()`, &want),
		save(),
	); err != nil {
		t.Fatalf("edit changed: %v", err)
	}
	if got := when(); got != want {
		t.Fatalf("changed when saved as %q, want %q", got, want)
	}
}

// A checked box saves true whatever its value attribute says, the rule
// the guide states: a box whose value is the literal "false" reads its
// checked state, not the submitted string.
func TestCheckedBoxWithValueFalseSavesTrue(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Do(tab,
		chromedp.Navigate(base+"/"),
		countIs(0),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#`+noteForm+` form').noValidate = true`),
		chromedp.SetValue(chromedp.CSS(`#f-title`), "cf"),
		chromedp.Evaluate[chromedp.Void](`const c = document.querySelector('#f-starred'); c.value = 'false'; c.checked = true;`),
		submit(),
		poll(`document.querySelector('[data-fui-local-count]').textContent === '1' || !!document.querySelector('#f-starred[aria-invalid="true"]')`),
	); err != nil {
		t.Fatalf("save: %v", err)
	}
	var invalid bool
	if err := chromedp.Do(tab, chromedptest.EvalInto(`!!document.querySelector('#f-starred[aria-invalid="true"]')`, &invalid)); err != nil {
		t.Fatal(err)
	}
	if invalid {
		t.Fatal("the form refused the save")
	}
	r := records(t, tab)[0]
	if r["starred"] != true {
		t.Fatalf("starred = %v, want true", r["starred"])
	}
}

// A number typed in a text control reads in the page's language, the
// one formatNumber writes in: "3,5" is 3.5 on a Spanish page, not a
// refusal. A stored number fills the control the same way, so an edit
// saved untouched keeps its value.
func TestNumberReadsPageLocale(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Do(tab,
		chromedp.Navigate(base+"/price"),
		poll(`!!(window.__gofastr && __gofastr._localForm)`),
		chromedp.Evaluate[chromedp.Void](`window.__saved = 0; document.addEventListener('gofastr:local-saved', () => window.__saved++)`),
	); err != nil {
		t.Fatalf("load: %v", err)
	}
	price := func(id string) any {
		t.Helper()
		var rec map[string]any
		if err := chromedp.Do(tab, chromedptest.EvalInto(`__gofastr.localdb.open('localentity-e2e').then((db) => db.get('prices', '`+id+`'))`, &rec, chromedp.EvalAwaitPromise)); err != nil {
			t.Fatal(err)
		}
		return rec["price"]
	}
	saves := 0
	for _, c := range []struct {
		lang, typed string
		want        float64
	}{
		{"es", "3,5", 3.5},
		{"es", "1.234,5", 1234.5},
		{"es", "2.5", 2.5},
		{"en", "1,234.5", 1234.5},
		{"en-IN", "12,34,567.8", 1234567.8},
		{"fr", "1 234,5", 1234.5},
	} {
		saves++
		var id string
		if err := chromedp.Do(tab,
			chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = '`+c.lang+`'`),
			chromedp.SetValue(chromedp.CSS(`#f-price`), c.typed),
			chromedp.Click(chromedp.CSS(`#price-form button[type=submit]`)),
			poll(`window.__saved === `+strconv.Itoa(saves)),
			chromedptest.EvalInto(`__gofastr.localdb.open('localentity-e2e').then((db) => db.list('prices', { index: 'by_created_at' })).then((rs) => rs[rs.length - 1].id)`, &id, chromedp.EvalAwaitPromise),
		); err != nil {
			t.Fatalf("%s %q: %v", c.lang, c.typed, err)
		}
		if got := price(id); got != c.want {
			t.Errorf("%s %q saved %v, want %v", c.lang, c.typed, got, c.want)
		}
	}

	var shown string
	saves++
	if err := chromedp.Do(tab,
		chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = 'es'`),
		chromedp.Evaluate[chromedp.Void](`__gofastr.localdb.open('localentity-e2e').then((db) => db.put('prices', {
			id: 'e1', price: 1234.5, created_at: '2024-01-01T00:00:00.000Z', updated_at: '2024-01-01T00:00:00.000Z' }))`, chromedp.EvalAwaitPromise),
		chromedp.Evaluate[chromedp.Void](`__gofastr._localForm.fill(document.querySelector('[data-fui-local-form]'), { id: 'e1', price: 1234.5 })`),
		chromedptest.Into(&shown, chromedp.Value(chromedp.CSS(`#f-price`))),
		chromedp.Click(chromedp.CSS(`#price-form button[type=submit]`)),
		poll(`window.__saved === `+strconv.Itoa(saves)),
	); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if shown != "1234,5" {
		t.Errorf("fill shows %q on a Spanish page, want 1234,5", shown)
	}
	if got := price("e1"); got != 1234.5 {
		t.Errorf("untouched edit saved %v, want 1234.5", got)
	}
}

// On a comma-decimal page only a text control the reader types into
// reads and shows the local mark: a range, a select, radios and a
// hidden input carry the browser's dot-decimal value both ways.
func TestMachineValuesStayDotDecimal(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	var shown []string
	if err := chromedp.Do(tab,
		chromedp.Navigate(base+"/dials"),
		poll(`!!(window.__gofastr && __gofastr._localForm)`),
		chromedp.Evaluate[chromedp.Void](`window.__saved = 0; document.addEventListener('gofastr:local-saved', () => window.__saved++)`),
		chromedp.Evaluate[chromedp.Void](`document.documentElement.lang = 'es'`),
		chromedp.Evaluate[chromedp.Void](`__gofastr.localdb.open('localentity-e2e').then((db) => db.put('dials', {
			id: 'd1', r: 0.3, s: 1.5, k: 0.125, h: 0.125, created_at: '2024-01-01T00:00:00.000Z', updated_at: '2024-01-01T00:00:00.000Z' }))`, chromedp.EvalAwaitPromise),
		chromedp.Evaluate[chromedp.Void](`__gofastr._localForm.fill(document.querySelector('[data-fui-local-form]'), { id: 'd1', r: 0.3, s: 1.5, k: 0.125, h: 0.125 })`),
		chromedptest.EvalInto(`(function(){ const f = document.querySelector('#dial-form form');
			const k = f.querySelector('[name=k]:checked');
			return [f.elements.r.value, f.elements.s.value, k ? k.value : '', f.elements.h.value]; })()`, &shown),
		chromedp.Click(chromedp.CSS(`#dial-form button[type=submit]`)),
		poll(`window.__saved === 1`),
	); err != nil {
		t.Fatalf("edit: %v", err)
	}
	if want := []string{"0.3", "1.5", "0.125", "0.125"}; strings.Join(shown, " ") != strings.Join(want, " ") {
		t.Errorf("fill shows %q, want %q", shown, want)
	}
	var rec map[string]any
	if err := chromedp.Do(tab, chromedptest.EvalInto(`__gofastr.localdb.open('localentity-e2e').then((db) => db.get('dials', 'd1'))`, &rec, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]float64{"r": 0.3, "s": 1.5, "k": 0.125, "h": 0.125} {
		if rec[k] != want {
			t.Errorf("%s saved %v, want %v", k, rec[k], want)
		}
	}
}

// A local form's <form> that arrives as the inserted node itself (a
// swap of the wrapper's content) is marked like one that arrives
// inside the wrapper: the kernel hands the scanner that node.
func TestLocalFormMarksInsertedForm(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(60*time.Second))
	var enctype string
	if err := chromedp.Do(tab,
		chromedp.Navigate(base+"/form"),
		poll(`!!(window.__gofastr && window.__gofastr.loadedModules && window.__gofastr.loadedModules['localentity-form'])`),
		chromedp.Evaluate[chromedp.Void](`(function(){
			var wrap = document.getElementById('`+noteForm+`');
			var f = wrap.querySelector('form');
			f.remove();
			f.removeAttribute('enctype');
			wrap.appendChild(f);
		})()`),
		chromedp.Sleep(200*time.Millisecond),
		chromedptest.EvalInto(`document.querySelector('#`+noteForm+` form').getAttribute('enctype') || ''`, &enctype),
	); err != nil {
		t.Fatalf("chromedp: %v", err)
	}
	if enctype != "application/json" {
		t.Fatalf("inserted local form enctype = %q, want application/json", enctype)
	}
}

// A Date field takes every year core/schema's Date takes. day() built
// the date with Date.UTC, which reads years 0-99 as 1900-1999, so
// 0050-01-01 came back as 1950-01-01, failed its own round-trip, and
// the form refused a date the server accepts (found by core-ui/check's
// dateutcyear lint).
func TestDateFieldKeepsYearsBelow100(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	if err := chromedp.Do(tab,
		chromedp.Navigate(base+"/"),
		countIs(0),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('#`+noteForm+` form').noValidate = true`),
		chromedp.SetValue(chromedp.CSS(`#f-title`), "y50"),
		chromedp.SetValue(chromedp.CSS(`#f-due`), "0050-01-01"),
		submit(),
		poll(`document.querySelector('[data-fui-local-count]').textContent === '1' || !!document.querySelector('#f-due[aria-invalid="true"]')`),
	); err != nil {
		t.Fatalf("save: %v", err)
	}
	var invalid bool
	if err := chromedp.Do(tab, chromedptest.EvalInto(`!!document.querySelector('#f-due[aria-invalid="true"]')`, &invalid)); err != nil {
		t.Fatal(err)
	}
	if invalid {
		t.Fatal("the form refused 0050-01-01, a date core/schema accepts")
	}
	if got := records(t, tab); len(got) != 1 || got[0]["due"] != "0050-01-01" {
		t.Fatalf("stored %v, want one record due 0050-01-01", got)
	}
}

// fill wrote the year without its leading zeros, so a datetime-local
// control holding a year-0050 stamp cleared itself and an untouched
// save dropped the field. The year is written the control's four-digit
// width.
func TestUntouchedDateTimeKeepsEarlyYears(t *testing.T) {
	base := startHost(t)
	tab := chromedptest.Context(t, chromedptest.Timeout(90*time.Second))
	const stored = "0050-01-01T14:30:45.123Z"
	edit := chromedp.Evaluate[chromedp.Void](`Array.from(document.querySelectorAll('[data-fui-local-item]'))
		.find((n) => n.textContent.includes('y5')).querySelector('[data-fui-local-edit] button').click()`)
	if err := chromedp.Do(tab,
		chromedp.Navigate(base+"/"),
		chromedp.Evaluate[chromedp.Void](`__gofastr.localdb.open('localentity-e2e').then((db) => db.put('notes', {
			id: 'y5', title: 'y5', when: '`+stored+`',
			created_at: '2024-01-01T00:00:00.000Z', updated_at: '2024-01-01T00:00:00.000Z' }))`, chromedp.EvalAwaitPromise),
		poll(`Array.from(document.querySelectorAll('[data-fui-local-item]')).some((n) => n.textContent.includes('y5'))`),
		edit,
		poll(`document.querySelector('#f-when').value.startsWith('0050-')`),
		save(),
	); err != nil {
		t.Fatalf("edit untouched: %v", err)
	}
	var rec map[string]any
	if err := chromedp.Do(tab, chromedptest.EvalInto(`__gofastr.localdb.open('localentity-e2e').then((db) => db.get('notes', 'y5'))`, &rec, chromedp.EvalAwaitPromise)); err != nil {
		t.Fatal(err)
	}
	if got, _ := rec["when"].(string); got != stored {
		t.Fatalf("untouched when saved as %q, want %q", got, stored)
	}
}
