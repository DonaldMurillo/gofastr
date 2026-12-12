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
