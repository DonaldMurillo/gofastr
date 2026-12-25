package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// postForm drives one urlencoded POST through the site's real router
// (same entry the deployed server uses) and returns the response code.
func postForm(t *testing.T, target, body string) int {
	t.Helper()
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	return rec.Code
}

// TestDemoFormBodiesCapped pins the sibling contract the /__site handlers
// already carry ("an uncapped POST is a memory lever on a public origin"):
// every public POST handler that parses a form caps its body. 4 MiB is
// deliberately below go1.27's 10 MiB stdlib urlencoded floor so the floor
// cannot mask the missing per-handler cap.
func TestDemoFormBodiesCapped(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", 4<<20)

	if code := postForm(t, "/forms/wizard", "wizard_action=next&_step=2&wd_name="+big); code != http.StatusRequestEntityTooLarge {
		t.Errorf("POST /forms/wizard with 4 MiB urlencoded body = %d, want 413: wizardDemoPost must wrap the body in http.MaxBytesReader before ParseForm — it is a sitemap-listed public form", code)
	}
	// The island path decodes JSON from the same capped body.
	{
		app := newTestApp(t)
		req := httptest.NewRequest(http.MethodPost, "/forms/wizard", strings.NewReader(`{"wd-name":"`+big+`"}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("POST /forms/wizard with a 4 MiB JSON body = %d, want 413: the island path must read through the same cap", rec.Code)
		}
	}

	// Legitimate small bodies still answer 200 (the cap must not refuse
	// the demo's own traffic).
	if code := postForm(t, "/forms/wizard", "wizard_action=next&_step=0&wd_name=abc"); code != http.StatusOK {
		t.Errorf("POST /forms/wizard with a small body = %d, want 200", code)
	}
}

// TestDemoSubmitDecodesStrictly pins the interactive/submit JSON decode:
// the body is client bytes, so it goes through handler.DecodeStrict — a
// duplicate or case-folded top-level key ({"message":"a","Message":"b"})
// is ambiguous input and must be refused, not silently resolved by the
// decoder's last-key-wins rule.
func TestDemoSubmitDecodesStrictly(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body, ctype string) int {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/interactive/submit", strings.NewReader(body))
		req.Header.Set("Content-Type", ctype)
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec.Code
	}

	if code := post(`{"message":"hello"}`, "application/json"); code != http.StatusOK {
		t.Errorf("POST /__site/interactive/submit with one message key = %d, want 200", code)
	}
	if code := post(`{"message":"a","message":"b"}`, "application/json"); code != http.StatusBadRequest {
		t.Errorf("POST /__site/interactive/submit with a duplicate message key = %d, want 400: the decode must go through handler.DecodeStrict so key ambiguity is refused", code)
	}
	if code := post(`{"message":"a","Message":"b"}`, "application/json"); code != http.StatusBadRequest {
		t.Errorf("POST /__site/interactive/submit with a case-folded duplicate key = %d, want 400: encoding/json matches struct tags case-insensitively, so DecodeStrict must refuse the ambiguity", code)
	}
}

func TestTextareaSummaryDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/textarea/summary", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{"incident_summary":"Too brief."}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "incident_summary") {
		t.Errorf("short summary = %d (%s), want 400 with incident_summary field error", rec.Code, rec.Body.String())
	}
	if rec := post(`{"incident_summary":"Primary replica stalled for 4m and failed over cleanly."}`); rec.Code != http.StatusNoContent {
		t.Errorf("valid summary = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if rec := post(`{"incident_summary":"` + strings.Repeat("x", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized summary = %d, want 413", rec.Code)
	}
}

// The browser's pattern attribute is advice: the endpoint refuses the
// same values on its own.
func TestSubdomainDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for subdomain, want := range map[any]int{
		"acme-2":                http.StatusOK,
		"123":                   http.StatusOK,
		123:                     http.StatusBadRequest,
		"acme qe.#$%@":          http.StatusBadRequest,
		"a.b":                   http.StatusBadRequest,
		"acme-":                 http.StatusBadRequest,
		"acme\n":                http.StatusBadRequest,
		strings.Repeat("a", 64): http.StatusBadRequest,
	} {
		body, err := json.Marshal(map[string]any{"subdomain": subdomain})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/__site/inputgroup/subdomain", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Errorf("subdomain %#v = %d (%s), want %d", subdomain, rec.Code, rec.Body.String(), want)
		}
	}
}

func TestTextFieldDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, tc := range []struct {
		slug, domain string
		want         int
		field        string
	}{
		{"acme-ops", "app.example.com", http.StatusNoContent, ""},
		{"12!@# ASDF^*()", "app.example.com", http.StatusBadRequest, "workspace_slug"},
		{"acme-ops", "bad domain still bad", http.StatusBadRequest, "custom_domain"},
		{"acme--ops", "app.example.com", http.StatusBadRequest, "workspace_slug"},
		{"acme-ops", "app-.example.com", http.StatusBadRequest, "custom_domain"},
	} {
		body, err := json.Marshal(map[string]string{"workspace_slug": tc.slug, "custom_domain": tc.domain})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "/__site/textfield/workspace", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		if rec.Code != tc.want || !strings.Contains(rec.Body.String(), tc.field) {
			t.Errorf("slug %q domain %q = %d (%s), want %d naming %q", tc.slug, tc.domain, rec.Code, rec.Body.String(), tc.want, tc.field)
		}
	}
}

func TestPasswordCheckDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/password/check", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{"passphrase":"short"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "passphrase") {
		t.Errorf("short passphrase = %d (%s), want 400 with passphrase field error", rec.Code, rec.Body.String())
	}
	if rec := post(`{"passphrase":"correct-horse-battery-staple"}`); rec.Code != http.StatusNoContent {
		t.Errorf("valid passphrase = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if rec := post(`{"passphrase":"` + strings.Repeat("x", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized passphrase = %d, want 413", rec.Code)
	}
}

func TestOneTimeCodeDemoVerify(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/onetimecode/verify", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{"code":"042819"}`); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "042819") {
		t.Errorf("leading-zero code = %d (%s), want 200 preserving 042819", rec.Code, rec.Body.String())
	}
	if rec := post(`{"code":"12ab56"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "code") {
		t.Errorf("non-digit code = %d (%s), want 400 with code field error", rec.Code, rec.Body.String())
	}
	if rec := post(`{"code":"` + strings.Repeat("0", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized code = %d, want 413", rec.Code)
	}
}

func TestNumberFieldSeatsDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/numberfield/seats", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{"max_seats":"75"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "max_seats") {
		t.Errorf("out-of-range seats = %d (%s), want 400 with max_seats error", rec.Code, rec.Body.String())
	}
	if rec := post(`{"max_seats":"25"}`); rec.Code != http.StatusNoContent {
		t.Errorf("valid seats = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if rec := post(`{"max_seats":"` + strings.Repeat("9", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized seats = %d, want 413", rec.Code)
	}
}

func TestCheckboxTermsDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/checkbox/terms", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "terms") {
		t.Errorf("unchecked terms = %d (%s), want 400 with terms error", rec.Code, rec.Body.String())
	}
	if rec := post(`{"terms":"accepted"}`); rec.Code != http.StatusNoContent {
		t.Errorf("checked terms = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if rec := post(`{"terms":"` + strings.Repeat("a", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized terms = %d, want 413", rec.Code)
	}
}

func TestSwitchMFADemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/switch/mfa", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "enforce_mfa") {
		t.Errorf("off switch = %d (%s), want 400 with enforce_mfa error", rec.Code, rec.Body.String())
	}
	if rec := post(`{"enforce_mfa":"true"}`); rec.Code != http.StatusNoContent {
		t.Errorf("on switch = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if rec := post(`{"enforce_mfa":"` + strings.Repeat("t", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized enforce_mfa = %d, want 413", rec.Code)
	}
}

func TestSelectRegionDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/select/region", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{"guide-tz":"UTC","region":""}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "region") {
		t.Errorf("empty region = %d (%s), want 400 with region error", rec.Code, rec.Body.String())
	}
	if rec := post(`{"guide-tz":"UTC","region":"eu"}`); rec.Code != http.StatusNoContent {
		t.Errorf("valid region = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if rec := post(`{"region":"` + strings.Repeat("u", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized region = %d, want 413", rec.Code)
	}
}

func TestDatePickerSingleMonthDemo(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	req := httptest.NewRequest(http.MethodGet, "/__site/datepicker/single-month?single_month=2027-01", nil)
	rec := httptest.NewRecorder()
	app.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "January 2027") {
		t.Fatalf("single-month demo = %d (%s), want 200 with January 2027", rec.Code, rec.Body.String())
	}
}

func TestFormProjectDemoValidation(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	post := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/__site/form/project", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Router().ServeHTTP(rec, req)
		return rec
	}

	if rec := post(`{"project_slug":"Bad Slug!","seat_limit":"0"}`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "project_slug") || !strings.Contains(rec.Body.String(), "seat_limit") {
		t.Errorf("invalid project = %d (%s), want 400 with both field errors", rec.Code, rec.Body.String())
	}
	if rec := post(`{"project_slug":"meridian-web","seat_limit":"5"}`); rec.Code != http.StatusNoContent {
		t.Errorf("valid project = %d (%s), want 204", rec.Code, rec.Body.String())
	}
	if rec := post(`{"project_slug":"` + strings.Repeat("a", 5<<10) + `"}`); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversized project = %d, want 413", rec.Code)
	}
}

// The InputGroup guide shows the pattern its example's code names.
func TestInputGroupGuideShowsItsPattern(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	newTestApp(t).Router().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/components/inputgroup", nil))
	if n := strings.Count(rec.Body.String(), "subdomainPattern"); n != 2 {
		t.Errorf("the page (%d) names subdomainPattern %d times, want its declaration and its use", rec.Code, n)
	}
}
