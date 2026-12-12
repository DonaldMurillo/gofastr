package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHandleSettingsJSONValidationContract(t *testing.T) {
	store := NewStore()
	h := handleSettings(store)

	postJSON := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/settings", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	if rec := postJSON(`{"workspace_name":"Baseline","region":"eu-west","alerts_email":"ops@example.com"}`); rec.Code != http.StatusOK {
		t.Fatalf("baseline POST status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	wantSaved := store.Settings()

	for _, tc := range []struct {
		name string
		body string
	}{
		{"null region", `{"workspace_name":"Valid","region":null}`},
		{"null alerts_email", `{"workspace_name":"Valid","alerts_email":null}`},
		{"numeric region", `{"workspace_name":"Valid","region":7}`},
		{"array alerts_email", `{"workspace_name":"Valid","alerts_email":[]}`},
		{"two-rune unicode name", `{"workspace_name":"éé"}`},
		{"bom padded short name", `{"workspace_name":"\uFEFFab"}`},
		{"nel padded short name", `{"workspace_name":"\u0085ab"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := postJSON(tc.body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("POST %s status = %d, want 400 (body=%s)", tc.body, rec.Code, rec.Body.String())
			}
			if got := store.Settings(); got != wantSaved {
				t.Errorf("stored settings mutated after 400: got %+v, want %+v", got, wantSaved)
			}
		})
	}

	if rec := postJSON(`{"workspace_name":"\uFEFFééé\u0085"}`); rec.Code != http.StatusOK {
		t.Fatalf("omitted-optional 3-rune POST status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := store.Settings(); got.WorkspaceName != "ééé" || got.Region != "us-east" {
		t.Errorf("stored settings = %+v, want WorkspaceName=ééé Region=us-east", got)
	}
}

func TestHandleSettingsMediaTypesAndFormErrors(t *testing.T) {
	store := NewStore()
	h := handleSettings(store)
	wantSaved := store.Settings()

	oversizedJSON := `{"workspace_name":"` + strings.Repeat("a", (1<<20)+16) + `"}`
	oversizedForm := "workspace_name=" + strings.Repeat("a", (1<<20)+16)
	cases := []struct {
		name   string
		target string
		ct     string
		body   string
		want   int
	}{
		{"text/plain with query", "/api/settings?workspace_name=Saved", "text/plain", "", http.StatusUnsupportedMediaType},
		{"malformed urlencoded", "/api/settings", "application/x-www-form-urlencoded", "workspace_name=Saved&region=%ZZ", http.StatusBadRequest},
		{"query param ignored", "/api/settings?workspace_name=QueryOnly", "application/x-www-form-urlencoded", "", http.StatusBadRequest},
		{"oversized json", "/api/settings", "application/json", oversizedJSON, http.StatusRequestEntityTooLarge},
		{"oversized form", "/api/settings", "application/x-www-form-urlencoded", oversizedForm, http.StatusRequestEntityTooLarge},
		{"mixed-case json", "/api/settings", "Application/JSON; charset=utf-8", `{"workspace_name":"MixedCase"}`, http.StatusOK},
	}
	for _, tc := range cases {
		req := httptest.NewRequest(http.MethodPost, tc.target, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", tc.ct)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: status = %d, want %d", tc.name, rec.Code, tc.want)
		}
		if tc.want != http.StatusOK && store.Settings() != wantSaved {
			t.Errorf("%s: mutated settings after %d", tc.name, tc.want)
		}
	}
}
