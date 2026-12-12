package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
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

	// Valid payload with explicit region establishes baseline stored state.
	if rec := postJSON(`{"workspace_name":"Baseline","region":"eu-west","alerts_email":"ops@example.com"}`); rec.Code != http.StatusOK {
		t.Fatalf("baseline POST status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	wantSaved := store.Settings()

	// Invalid payloads must return 400 and leave stored settings unchanged.
	for _, tc := range []struct {
		name string
		body string
	}{
		{"null region", `{"workspace_name":"Valid","region":null}`},
		{"null alerts_email", `{"workspace_name":"Valid","alerts_email":null}`},
		{"null api_key", `{"workspace_name":"Valid","api_key":null}`},
		{"null maintenance_date", `{"workspace_name":"Valid","maintenance_date":null}`},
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

	// Omitted optional fields and 3-rune Unicode names succeed with BOM/NEL trimmed.
	if rec := postJSON(`{"workspace_name":"\uFEFFééé\u0085"}`); rec.Code != http.StatusOK {
		t.Fatalf("omitted-optional 3-rune POST status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if got := store.Settings(); got.WorkspaceName != "ééé" || got.Region != "us-east" {
		t.Errorf("stored settings = %+v, want WorkspaceName=ééé Region=us-east", got)
	}
}

func TestCatalogRefreshURLPreservesQueryAndPage(t *testing.T) {
	q := url.Values{"q": {"alpha"}}
	if got := catalogRefreshURL(q, 2); got != "/catalog?page=2&q=alpha" {
		t.Errorf("catalogRefreshURL(q=alpha, 2) = %q, want /catalog?page=2&q=alpha", got)
	}
	if got := catalogRefreshURL(url.Values{}, 1); got != "/catalog" {
		t.Errorf("catalogRefreshURL(empty, 1) = %q, want /catalog", got)
	}
}

func TestParsePositiveIntIDRejectsNonCanonical(t *testing.T) {
	if id, ok := parsePositiveIntID("42"); !ok || id != 42 {
		t.Errorf("parsePositiveIntID(\"42\") = (%d, %v), want (42, true)", id, ok)
	}
	for _, bad := range []string{"", "0", "01", "+1", "-1", "42abc", " 42"} {
		if id, ok := parsePositiveIntID(bad); ok {
			t.Errorf("parsePositiveIntID(%q) = (%d, true), want rejected", bad, id)
		}
	}
}
