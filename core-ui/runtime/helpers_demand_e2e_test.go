package runtime

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chromedp/chromedp"

	"github.com/DonaldMurillo/gofastr/internal/chromedptest"
)

func TestHelpersLoadWithoutWidgets(t *testing.T) {
	chromedptest.Parallel(t)
	cases := map[string]string{
		"fill":                   `<input id="target"><button data-cui-fill-input="#target">Fill</button>`,
		"elapsed":                `<span data-cui-tick-elapsed="1"></span>`,
		"persist":                `<textarea data-cui-persist-storage="probe"></textarea>`,
		"count":                  `<input id="source"><span data-cui-charcount-source="#source"></span>`,
		"clear":                  `<textarea data-cui-clear-on-esc></textarea>`,
		"enter":                  `<form data-cui-submit-on-enter><textarea></textarea></form>`,
		"invalid":                `<form data-cui-disable-when-invalid><input required><button>Save</button></form>`,
		"invalid-button":         `<form><input required><button data-cui-disable-when-invalid>Save</button><button type="submit">Other</button></form>`,
		"invalid-external":       `<form id="save"><input required></form><button form="save" data-cui-disable-when-invalid>Save</button>`,
		"invalid-image":          `<form data-cui-disable-when-invalid><input required><input type="image" alt="Save"></form>`,
		"invalid-image-marker":   `<form><input required><input type="image" data-cui-disable-when-invalid alt="Save"></form>`,
		"invalid-external-image": `<form id="save" data-cui-disable-when-invalid><input required></form><input type="image" form="save" alt="Save">`,
		"invalid-external-field": `<form id="save" data-cui-disable-when-invalid><button>Save</button></form><input form="save" required>`,
	}
	for name, markup := range cases {
		for _, inserted := range []bool{false, true} {
			mode := "boot"
			body := markup
			if inserted {
				mode, body = "insert", ""
			}
			t.Run(name+"/"+mode, func(t *testing.T) { helpersLoadOnDemand(t, name, markup, body, inserted) })
		}
	}
}

// helpersLoadOnDemand loads a page with body, inserts markup after boot
// when inserted, and checks the helper module loads only for the marker
// and, for the invalid cases, follows the form's validity.
func helpersLoadOnDemand(t *testing.T, name, markup, body string, inserted bool) {
	if !slices.Contains(NeededModules(markup), "widgethelpers") {
		t.Error("server preloads omit the helper module")
	}
	url := widgetHelpersServer(t, body)
	ctx := chromedptest.Context(t, chromedptest.Reusable())
	chromedptest.MustDo(t, ctx,
		chromedp.Navigate(url),
		chromedp.Poll[chromedp.Void](`typeof window.__gofastr?.loadModule === 'function'`),
	)
	if inserted {
		insertHelperMarkup(t, ctx, markup)
	}
	chromedptest.MustDof(t, ctx, markup+" did not demand-load helpers", chromedp.Poll[chromedp.Void](`!!window.__gofastr.loadedModules?.widgethelpers`,
		chromedp.WithPollingTimeout(2*time.Second)))
	if strings.HasPrefix(name, "invalid") {
		helpersFollowValidity(t, ctx, name)
	}
}

// insertHelperMarkup checks the helpers have not loaded yet and inserts
// markup into main.
func insertHelperMarkup(t *testing.T, ctx context.Context, markup string) {
	t.Helper()
	var loaded bool
	encoded, _ := json.Marshal(markup)
	chromedptest.MustDo(t, ctx,
		chromedptest.EvalInto(`!!window.__gofastr.loadedModules?.widgethelpers`, &loaded),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('main').insertAdjacentHTML('beforeend', `+string(encoded)+`)`),
	)
	if loaded {
		t.Fatal("helpers loaded without any helper marker")
	}
}

// helpersFollowValidity checks the page's submitter is disabled exactly
// while its form is invalid, through input, change and reset.
func helpersFollowValidity(t *testing.T, ctx context.Context, name string) {
	t.Helper()
	if name == "invalid-button" {
		var disabled bool
		if err := chromedp.Do(ctx, chromedptest.EvalInto(`document.querySelectorAll('button')[1].disabled`, &disabled)); err != nil || disabled {
			t.Fatalf("unmarked sibling disabled=%v, err=%v", disabled, err)
		}
	}
	chromedptest.MustDof(t, ctx, "invalid-state helper did not follow form validity",
		chromedp.Poll[chromedp.Void](`document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(() => { const field = document.querySelector('input:not([type="image"])'); field.value = 'valid'; field.dispatchEvent(new Event('input', {bubbles:true})); })()`),
		chromedp.Poll[chromedp.Void](`!document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(() => { const field = document.querySelector('input:not([type="image"])'); field.value = ''; field.dispatchEvent(new Event('change', {bubbles:true})); })()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`(() => { const field = document.querySelector('input:not([type="image"])'); field.value = 'valid'; field.dispatchEvent(new Event('change', {bubbles:true})); })()`),
		chromedp.Poll[chromedp.Void](`!document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
		chromedp.Evaluate[chromedp.Void](`document.querySelector('form').reset()`),
		chromedp.Poll[chromedp.Void](`document.querySelector('button,input[type="image"]').disabled`, chromedp.WithPollingTimeout(2*time.Second)),
	)
}

// An unmarked control inserted into a form the helper already wired
// takes part at once: a submitter starts disabled under an invalid
// form, and a required field disables a valid form's submitters,
// without waiting for the next input event.
func TestValidityTracksInsertedControls(t *testing.T) {
	chromedptest.Parallel(t)
	cases := map[string]struct{ body, insert, want string }{
		"submitter":          {`<form id="vf" data-cui-disable-when-invalid><input required><button>Save</button></form>`, `document.getElementById('vf').insertAdjacentHTML('beforeend', '<button id="late">Again</button>')`, `document.getElementById('late').disabled`},
		"external-submitter": {`<form id="vf" data-cui-disable-when-invalid><input required><button>Save</button></form>`, `document.querySelector('main').insertAdjacentHTML('beforeend', '<input id="late" type="image" form="vf" alt="Again">')`, `document.getElementById('late').disabled`},
		"field":              {`<form id="vf" data-cui-disable-when-invalid><input value="ok"><button id="late">Save</button></form>`, `document.getElementById('vf').insertAdjacentHTML('afterbegin', '<p><input required></p>')`, `document.getElementById('late').disabled`},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			ctx := chromedptest.Context(t, chromedptest.Reusable())
			if err := chromedp.Do(ctx,
				chromedp.Navigate(widgetHelpersServer(t, tc.body)),
				chromedp.Poll[chromedp.Void](`!!window.__gofastr?.loadedModules?.widgethelpers`, chromedp.WithPollingTimeout(2*time.Second)),
				chromedp.Sleep(100*time.Millisecond),
				chromedp.Evaluate[chromedp.Void](tc.insert),
				chromedp.Poll[chromedp.Void](tc.want, chromedp.WithPollingTimeout(2*time.Second)),
			); err != nil {
				t.Fatalf("inserted control did not follow form validity: %v", err)
			}
		})
	}
}
