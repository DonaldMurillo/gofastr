package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// wizardPost drives one POST to the wizard through the site's real
// router, the same entry the deployed server uses.
func wizardPost(t *testing.T, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodPost, wizardDemoPath, strings.NewReader(body))
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec
}

// The wizard's form is novalidate because the server owns validation,
// so the handler has to actually do it: a blank or malformed value on
// the submitted step re-renders that step with the field's error set
// and the summary populated, and the flow neither advances nor
// confirms. The confirmation (id wd-done) is the only place a
// submission shows, so its absence proves nothing was accepted.
func TestWizardDemoValidatesBeforeAdvancing(t *testing.T) {
	t.Parallel()
	post := func(body string) (int, string) {
		t.Helper()
		rec := wizardPost(t, "application/x-www-form-urlencoded", body)
		return rec.Code, rec.Body.String()
	}

	// An empty step-one submit stays on step one with both messages.
	code, body := post("wizard_action=next&_step=0")
	if code != http.StatusOK {
		t.Fatalf("empty submit = %d, want 200", code)
	}
	if !strings.Contains(body, "Personal info") {
		t.Errorf("an empty step-one submit advanced past step one:\n%s", firstN(body, 600))
	}
	if !strings.Contains(body, "Your full name is required.") || !strings.Contains(body, "Your email is required.") {
		t.Errorf("the blank fields' messages are missing:\n%s", firstN(body, 600))
	}
	// The summary and its focus hook are on the page, so the failed
	// submit is announced, not just drawn.
	if !strings.Contains(body, `data-hui-form-errors`) || !strings.Contains(body, `id="wd-form-errors"`) {
		t.Errorf("the validation summary or its focus hook is missing:\n%s", firstN(body, 600))
	}
	if strings.Contains(body, `id="wd-done"`) {
		t.Errorf("a failed step-one submit confirmed")
	}

	// A malformed email keeps the reader on step one too.
	code, body = post("wizard_action=next&_step=0&wd-name=Ada+Lovelace&wd-email=not-an-email")
	if code != http.StatusOK {
		t.Fatalf("malformed email submit = %d, want 200", code)
	}
	if !strings.Contains(body, "Personal info") || !strings.Contains(body, "That email address does not look right.") {
		t.Errorf("a malformed email advanced or lost its message:\n%s", firstN(body, 600))
	}
	if strings.Contains(body, `id="wd-done"`) {
		t.Errorf("a malformed-email submit confirmed")
	}

	// A valid step-one submit advances to Preferences with no summary.
	code, body = post("wizard_action=next&_step=0&wd-name=Ada+Lovelace&wd-email=ada@example.com")
	if code != http.StatusOK {
		t.Fatalf("valid submit = %d, want 200", code)
	}
	if !strings.Contains(body, "Preferences") {
		t.Errorf("a valid step-one submit did not advance:\n%s", firstN(body, 600))
	}
	if strings.Contains(body, "data-hui-form-errors") {
		t.Errorf("a valid submit carries the error surface:\n%s", firstN(body, 600))
	}

	// A post of the FINAL step carrying only the final field must not
	// confirm. The step number comes from the client, so trusting it
	// is how a reader skips the name and the email entirely; the
	// answer is the first step that is wrong, with its messages.
	code, body = post("wizard_action=next&_step=2&wd-comments=ok")
	if code != http.StatusOK {
		t.Fatalf("final submit without the earlier fields = %d, want 200", code)
	}
	if strings.Contains(body, `id="wd-done"`) {
		t.Fatalf("a final-step post skipped the earlier required fields and confirmed:\n%s", firstN(body, 700))
	}
	for _, want := range []string{"Personal info", "Your full name is required.", "Your email is required."} {
		if !strings.Contains(body, want) {
			t.Errorf("the answer does not send the reader back to the first wrong step (%q missing):\n%s", want, firstN(body, 700))
		}
	}

	// Carrying every required field, the same final post confirms and
	// shows what the server received.
	code, body = post("wizard_action=next&_step=2&wd-name=Ada+Lovelace&wd-email=ada@example.com&wd-theme=dark&wd-comments=Looks+good")
	if code != http.StatusOK || !strings.Contains(body, `id="wd-done"`) {
		t.Fatalf("a complete final submit = %d, want the confirmation page:\n%s", code, firstN(body, 700))
	}
	for _, want := range []string{"Ada Lovelace", "ada@example.com", "dark", "Looks good"} {
		if !strings.Contains(body, want) {
			t.Errorf("the confirmation does not show the submitted %q", want)
		}
	}
}

// The script-off answer is a whole page from the host's document
// pipeline: the site layout, the host's stylesheets and runtime, and
// no caching, since the page echoes what the reader typed. Nothing the
// reader typed is redirected into a URL.
func TestWizardDemoNativePostRendersThroughTheHost(t *testing.T) {
	t.Parallel()
	rec := wizardPost(t, "application/x-www-form-urlencoded",
		"wizard_action=next&_step=0&wd-name=Ada+Lovelace&wd-email=ada@example.com")
	if rec.Code != http.StatusOK {
		t.Fatalf("native POST = %d, want 200", rec.Code)
	}
	if loc := rec.Header().Get("Location"); loc != "" {
		t.Errorf("native POST redirected to %q; the values must stay in the body", loc)
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("native POST Cache-Control = %q, want no-store", cc)
	}
	body := rec.Body.String()
	for _, want := range []string{
		"<!doctype html>",
		"<title>Wizard demo",
		"/__gofastr/runtime",
		`data-cui-signal="` + wizardDemoSignal + `"`,
		"Preferences",
	} {
		if !strings.Contains(strings.ToLower(body), strings.ToLower(want)) {
			t.Errorf("native POST answer lacks %q:\n%s", want, firstN(body, 900))
		}
	}

	// GET renders the same screen through the same pipeline.
	app := newTestApp(t)
	get := httptest.NewRecorder()
	app.Router().ServeHTTP(get, httptest.NewRequest(http.MethodGet, wizardDemoPath, nil))
	if get.Code != http.StatusOK || !strings.Contains(get.Body.String(), "Personal info") ||
		!strings.Contains(get.Body.String(), `data-cui-signal="`+wizardDemoSignal+`"`) {
		t.Fatalf("GET %s = %d, want the wizard screen at step one:\n%s", wizardDemoPath, get.Code, firstN(get.Body.String(), 900))
	}
}

// The island RPC sends the form as JSON and gets back the region's
// content alone: no document, the same validation, and the
// confirmation on a complete final submit.
func TestWizardDemoIslandAnswersTheRegion(t *testing.T) {
	t.Parallel()
	rec := wizardPost(t, "application/json", `{"wizard_action":"next","_step":"0","wd-name":"","wd-email":""}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("island empty submit = %d, want 200 (the errors are the answer)", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(strings.ToLower(body), "<!doctype") || strings.Contains(body, "<html") {
		t.Fatalf("the island answer is a whole document:\n%s", firstN(body, 600))
	}
	if !strings.Contains(body, "Your full name is required.") || !strings.Contains(body, `id="wd-form-errors"`) {
		t.Errorf("the island answer lacks the failed step's errors:\n%s", firstN(body, 600))
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("island Cache-Control = %q, want no-store", cc)
	}

	rec = wizardPost(t, "application/json", `{"wizard_action":"next","_step":"0","wd-name":"Ada","wd-email":"ada@example.com"}`)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, "Preferences") ||
		!strings.Contains(body, `value="ada@example.com"`) {
		t.Errorf("a valid island submit = %d, want step two carrying the email:\n%s", rec.Code, firstN(body, 900))
	}

	rec = wizardPost(t, "application/json", `{"wizard_action":"next","_step":"2","wd-name":"Ada","wd-email":"ada@example.com","wd-theme":"light","wd-comments":"ok"}`)
	if body := rec.Body.String(); rec.Code != http.StatusOK || !strings.Contains(body, `id="wd-done"`) || !strings.Contains(body, "ada@example.com") {
		t.Errorf("a complete island submit = %d, want the confirmation:\n%s", rec.Code, firstN(body, 900))
	}
}
