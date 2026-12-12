package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestHandleSettingsUnicodeTrimAndLengthParity(t *testing.T) {
	srv := &htmxServer{store: NewStore()}
	postForm := func(name string) *httptest.ResponseRecorder {
		form := url.Values{"workspace_name": {name}, "region": {"eu-west"}, "alerts_email": {"\uFEFFops@example.com\u0085"}}
		req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		rec := httptest.NewRecorder()
		srv.handleSettingsPost(rec, req)
		return rec
	}

	if rec := postForm("Baseline"); rec.Code != http.StatusOK {
		t.Fatalf("baseline POST = %d, want 200", rec.Code)
	}
	wantSaved := srv.store.Settings()

	for _, bad := range []string{"", "éé", "\uFEFFab", "\u0085ab"} {
		rec := postForm(bad)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("POST %q status = %d, want 400", bad, rec.Code)
		}
		if got := srv.store.Settings(); got != wantSaved {
			t.Errorf("stored settings changed on 400 for %q: got %+v, want %+v", bad, got, wantSaved)
		}
	}

	if rec := postForm("\uFEFFééé\u0085"); rec.Code != http.StatusOK {
		t.Fatalf("POST trimmed 3-rune name status = %d, want 200", rec.Code)
	}
	got := srv.store.Settings()
	if got.WorkspaceName != "ééé" || got.AlertsEmail != "ops@example.com" {
		t.Errorf("stored settings = %+v, want WorkspaceName=ééé AlertsEmail=ops@example.com", got)
	}
}

func TestHandleArchiveRejectsNonCanonicalIDs(t *testing.T) {
	srv := &htmxServer{store: NewStore()}
	for _, bad := range []string{"01", "+1", "0", "-1", "42abc"} {
		req := httptest.NewRequest(http.MethodPost, "/api/items/"+bad+"/archive", nil)
		req.SetPathValue("id", bad)
		rec := httptest.NewRecorder()
		srv.handleArchive(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("archive %q status = %d, want 400", bad, rec.Code)
		}
	}
	if _, ok := srv.store.Get(1); !ok {
		t.Fatalf("item 1 was unexpectedly archived by noncanonical ID")
	}
}

func TestHandleSettingsRejectsUnsupportedMediaAndBadForm(t *testing.T) {
	srv := &htmxServer{store: NewStore()}
	wantSaved := srv.store.Settings()

	for _, tc := range []struct {
		name   string
		target string
		ct     string
		body   string
		want   int
	}{
		{"text/plain with query", "/api/settings?workspace_name=Saved", "text/plain", "", http.StatusUnsupportedMediaType},
		{"malformed urlencoded", "/api/settings", "application/x-www-form-urlencoded", "workspace_name=Saved&region=%ZZ", http.StatusBadRequest},
		{"query param ignored", "/api/settings?workspace_name=QueryOnly", "application/x-www-form-urlencoded", "", http.StatusBadRequest},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.target, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.ct)
		rec := httptest.NewRecorder()
		srv.handleSettingsPost(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
		if srv.store.Settings() != wantSaved {
			t.Errorf("%s: mutated settings after %d", tc.name, tc.want)
		}
	}
}
