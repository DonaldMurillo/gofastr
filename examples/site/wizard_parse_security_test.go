package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWizardRefusesMalformedForm(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, body := range []string{"wd_name=%zz", "wizard_action=%G1", "wd_email=%Q2", "wd_name=a;b=c"} {
		t.Run(body, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, wizardDemoPath, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			response := httptest.NewRecorder()
			app.Router().ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || response.Body.String() != "invalid form\n" {
				t.Fatalf("malformed form response = %d %q, want constant 400", response.Code, response.Body.String())
			}
		})
	}
}

// The island body is client JSON, so it goes through handler.DecodeStrict:
// malformed JSON, a duplicate or case-folded key, an unknown key and a
// non-string value are refused with a constant 400 that echoes nothing.
func TestWizardIslandRefusesMalformedJSON(t *testing.T) {
	t.Parallel()
	app := newTestApp(t)
	for _, body := range []string{
		`{"wd-name":`,
		`{"wd-name":"a","wd-name":"b"}`,
		`{"wd-name":"a","WD-NAME":"b"}`,
		`{"wd-name":"a","is_admin":"yes"}`,
		`{"wd-name":["a","b"]}`,
	} {
		t.Run(body, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, wizardDemoPath, strings.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			app.Router().ServeHTTP(response, request)
			if response.Code != http.StatusBadRequest || response.Body.String() != "invalid JSON body\n" {
				t.Fatalf("malformed island body response = %d %q, want constant 400", response.Code, response.Body.String())
			}
		})
	}
}
